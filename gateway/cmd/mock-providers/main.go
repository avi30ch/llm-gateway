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

func main() {
	addr := getenv("MOCK_ADDR", ":8081")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/chat/completions", handleOpenAI)
	mux.HandleFunc("POST /model/{model}/invoke", handleBedrock)
	mux.HandleFunc("POST /model/{model}/invoke-with-response-stream", handleBedrockStream)

	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("mock providers listening on %s", addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func handleOpenAI(w http.ResponseWriter, r *http.Request) {
	if delayOrFail(w, r, "openai") {
		return
	}
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		MaxTokens *int `json:"max_tokens"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "invalid json"}})
		return
	}
	prompt := estimateMessages(req.Messages)
	reply := mockReply("openai", req.Model, lastUser(req.Messages))
	completion := estimateText(reply)
	if req.Stream {
		streamOpenAI(w, req.Model, reply, prompt, completion)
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

func handleBedrock(w http.ResponseWriter, r *http.Request) {
	if delayOrFail(w, r, "bedrock") {
		return
	}
	model := r.PathValue("model")
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		System string `json:"system"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid json"})
		return
	}
	prompt := estimateMessages(req.Messages) + estimateText(req.System)
	reply := mockReply("bedrock", model, lastUser(req.Messages))
	completion := estimateText(reply)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":          fmt.Sprintf("msg_mock_%d", time.Now().UnixNano()),
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"stop_reason": "end_turn",
		"content":     []map[string]string{{"type": "text", "text": reply}},
		"usage":       map[string]int{"input_tokens": prompt, "output_tokens": completion},
	})
}

func handleBedrockStream(w http.ResponseWriter, r *http.Request) {
	if delayOrFail(w, r, "bedrock") {
		return
	}
	model := r.PathValue("model")
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	prompt := estimateMessages(req.Messages)
	reply := mockReply("bedrock", model, lastUser(req.Messages))
	completion := estimateText(reply)

	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	writeSSE(w, map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"usage": map[string]int{"input_tokens": prompt, "output_tokens": 0},
		},
	})
	if flusher != nil {
		flusher.Flush()
	}
	for _, part := range splitChunks(reply, 12) {
		writeSSE(w, map[string]any{
			"type":  "content_block_delta",
			"delta": map[string]string{"type": "text_delta", "text": part},
		})
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeSSE(w, map[string]any{
		"type":  "message_delta",
		"usage": map[string]int{"output_tokens": completion},
	})
	_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func streamOpenAI(w http.ResponseWriter, model, reply string, prompt, completion int) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	id := fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	writeSSE(w, map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []map[string]any{{"index": 0, "delta": map[string]string{"role": "assistant"}, "finish_reason": nil}},
	})
	if flusher != nil {
		flusher.Flush()
	}
	for _, part := range splitChunks(reply, 12) {
		writeSSE(w, map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]string{"content": part}, "finish_reason": nil}},
		})
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeSSE(w, map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage": map[string]int{
			"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion,
		},
	})
	_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func delayOrFail(w http.ResponseWriter, r *http.Request, provider string) bool {
	if ms := getenv("MOCK_LATENCY_MS", ""); ms != "" {
		if n, err := strconv.Atoi(ms); err == nil && n > 0 {
			time.Sleep(time.Duration(n) * time.Millisecond)
		}
	}
	if v := r.Header.Get("X-Mock-Latency-Ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			time.Sleep(time.Duration(n) * time.Millisecond)
		}
	}
	force := os.Getenv("MOCK_" + strings.ToUpper(provider) + "_STATUS")
	if force == "" {
		force = r.Header.Get("X-Mock-Status")
	}
	if force != "" && force != "200" {
		code, _ := strconv.Atoi(force)
		if code == 0 {
			code = 500
		}
		if code == 599 {
			time.Sleep(2 * time.Second)
		}
		writeJSON(w, code, map[string]any{"error": map[string]string{"message": "mock forced failure"}})
		return true
	}
	return false
}

func mockReply(provider, model, prompt string) string {
	if prompt == "" {
		prompt = "(empty)"
	}
	if len(prompt) > 80 {
		prompt = prompt[:80]
	}
	return fmt.Sprintf("mock %s/%s reply to: %s", provider, model, prompt)
}

func lastUser(messages []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return messages[i].Content
		}
	}
	if len(messages) > 0 {
		return messages[len(messages)-1].Content
	}
	return ""
}

func estimateMessages(messages []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) int {
	total := 2
	for _, m := range messages {
		total += 4 + estimateText(m.Role) + estimateText(m.Content)
	}
	return total
}

func estimateText(s string) int {
	if s == "" {
		return 0
	}
	n := utf8.RuneCountInString(s)
	tokens := (n + 3) / 4
	if tokens < 1 {
		return 1
	}
	return tokens
}

func splitChunks(s string, n int) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	runes := []rune(s)
	for i := 0; i < len(runes); i += n {
		end := i + n
		if end > len(runes) {
			end = len(runes)
		}
		out = append(out, string(runes[i:end]))
	}
	return out
}

func writeSSE(w http.ResponseWriter, payload any) {
	raw, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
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
