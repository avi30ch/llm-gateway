package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Stand-in for OpenAI and Anthropic-on-Bedrock. Used by local compose, kind, and CI.
func main() {
	addr := getenv("MOCK_ADDR", ":8081")
	latency := durationMS("MOCK_LATENCY_MS", 20)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAI(w, r, latency)
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		handleAnthropic(w, r, latency, "")
	})
	mux.HandleFunc("POST /model/{model}/invoke", func(w http.ResponseWriter, r *http.Request) {
		handleAnthropic(w, r, latency, r.PathValue("model"))
	})

	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("mock llm listening on %s (latency %s)", addr, latency)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func handleOpenAI(w http.ResponseWriter, r *http.Request, latency time.Duration) {
	var req struct {
		Model     string `json:"model"`
		Stream    bool   `json:"stream"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if status, msg := failFor(req.Model, r); status != 0 {
		writeJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
		return
	}
	time.Sleep(latency)

	prompt := estimateMessages(req.Messages)
	reply := replyFor(lastUser(req.Messages), req.Model)
	completion := estimateText(reply)
	if req.Stream {
		writeOpenAIStream(w, req.Model, reply, prompt, completion)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]string{"role": "assistant", "content": reply},
			"finish_reason": "stop",
		}},
		"usage": map[string]int{
			"prompt_tokens":     prompt,
			"completion_tokens": completion,
			"total_tokens":      prompt + completion,
		},
	})
}

func handleAnthropic(w http.ResponseWriter, r *http.Request, latency time.Duration, model string) {
	var req struct {
		MaxTokens int    `json:"max_tokens"`
		System    string `json:"system"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if model == "" {
		model = "anthropic.claude-3-haiku-20240307-v1:0"
	}
	if status, msg := failFor(model, r); status != 0 {
		writeJSON(w, status, map[string]string{"message": msg})
		return
	}
	time.Sleep(latency)

	msgs := make([]struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{Role: "system", Content: req.System})
	}
	msgs = append(msgs, req.Messages...)
	prompt := estimateMessages(msgs)
	reply := replyFor(lastUser(req.Messages), model)
	completion := estimateText(reply)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":    fmt.Sprintf("msg_mock_%d", time.Now().UnixNano()),
		"type":  "message",
		"role":  "assistant",
		"model": model,
		"content": []map[string]string{{
			"type": "text",
			"text": reply,
		}},
		"stop_reason": "end_turn",
		"usage": map[string]int{
			"input_tokens":  prompt,
			"output_tokens": completion,
		},
	})
}

func writeOpenAIStream(w http.ResponseWriter, model, reply string, prompt, completion int) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	id := fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano())
	parts := splitChunks(reply, 12)
	for _, part := range parts {
		chunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   model,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]string{"content": part},
			}},
		}
		payload, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}
	final := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"delta":         map[string]string{},
			"finish_reason": "stop",
		}},
		"usage": map[string]int{
			"prompt_tokens":     prompt,
			"completion_tokens": completion,
			"total_tokens":      prompt + completion,
		},
	}
	payload, _ := json.Marshal(final)
	fmt.Fprintf(w, "data: %s\n\n", payload)
	fmt.Fprintf(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func failFor(model string, r *http.Request) (int, string) {
	if v := r.Header.Get("X-Mock-Status"); v != "" {
		code, _ := strconv.Atoi(v)
		if code >= 400 {
			return code, "injected mock failure"
		}
	}
	lower := strings.ToLower(model)
	switch {
	case strings.Contains(lower, "fail"):
		return http.StatusInternalServerError, "injected provider error"
	case strings.Contains(lower, "throttle"):
		return http.StatusTooManyRequests, "injected throttle"
	default:
		return 0, ""
	}
}

func replyFor(user, model string) string {
	user = strings.TrimSpace(user)
	if user == "" {
		user = "hello"
	}
	return fmt.Sprintf("mock:%s: %s", model, user)
}

func lastUser(messages []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" || messages[i].Role == "" {
			return messages[i].Content
		}
	}
	return ""
}

func estimateMessages(messages []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) int {
	n := 3
	for _, m := range messages {
		n += 4 + estimateText(m.Role) + estimateText(m.Content)
	}
	return n
}

func estimateText(s string) int {
	if s == "" {
		return 0
	}
	n := (len(s) + 3) / 4
	runes := utf8.RuneCountInString(s)
	if (runes+3)/4 > n {
		n = (runes + 3) / 4
	}
	if n < 1 {
		return 1
	}
	return n
}

func splitChunks(s string, size int) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	for len(s) > 0 {
		if len(s) <= size {
			out = append(out, s)
			break
		}
		out = append(out, s[:size])
		s = s[size:]
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func durationMS(key string, fallback int) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return time.Duration(fallback) * time.Millisecond
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return time.Duration(fallback) * time.Millisecond
	}
	return time.Duration(n) * time.Millisecond
}
