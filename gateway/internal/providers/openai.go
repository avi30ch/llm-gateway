package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
	"github.com/avi30ch/llm-gateway/gateway/internal/tokens"
)

type OpenAI struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewOpenAI(name, baseURL, apiKey string, timeout time.Duration) *OpenAI {
	if name == "" {
		name = "openai"
	}
	return &OpenAI{
		name:    name,
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		client:  &http.Client{Timeout: timeout},
	}
}

func (p *OpenAI) Name() string { return p.name }

func (p *OpenAI) Complete(ctx context.Context, call Call) (Result, error) {
	payload := call.Req
	payload.Model = call.Model
	payload.Stream = false
	body, err := json.Marshal(payload)
	if err != nil {
		return Result{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		return Result{}, fmt.Errorf("%w: %v", ErrRetryable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return Result{}, &HTTPError{Status: resp.StatusCode, Body: string(raw), Message: fmt.Sprintf("openai status %d", resp.StatusCode)}
	}

	var out openai.ChatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{}, fmt.Errorf("decode openai response: %w", err)
	}
	if out.Usage.TotalTokens == 0 {
		out.Usage = usageFromText(call.Req, out)
	}
	return Result{Response: out, Raw: raw}, nil
}

func (p *OpenAI) Stream(ctx context.Context, call Call, w StreamWriter) (openai.Usage, error) {
	payload := call.Req
	payload.Model = call.Model
	payload.Stream = true
	if payload.StreamOptions == nil {
		payload.StreamOptions = &openai.StreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return openai.Usage{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return openai.Usage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	// Streaming uses a client without a global timeout so long generations can finish.
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return openai.Usage{}, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		return openai.Usage{}, fmt.Errorf("%w: %v", ErrRetryable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return openai.Usage{}, &HTTPError{Status: resp.StatusCode, Body: string(raw), Message: fmt.Sprintf("openai stream status %d", resp.StatusCode)}
	}

	var usage openai.Usage
	var output strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk openai.StreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
		for _, c := range chunk.Choices {
			output.WriteString(c.Delta.Content)
		}
		if err := w.WriteChunk(chunk); err != nil {
			return usage, err
		}
	}
	if err := scanner.Err(); err != nil {
		return usage, err
	}
	if err := w.WriteDone(); err != nil {
		return usage, err
	}
	if usage.TotalTokens == 0 {
		prompt := tokens.EstimateMessages(call.Req.Messages)
		completion := tokens.EstimateText(output.String())
		usage = openai.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
	}
	return usage, nil
}

func usageFromText(req openai.ChatRequest, resp openai.ChatResponse) openai.Usage {
	prompt := tokens.EstimateMessages(req.Messages)
	completion := 0
	if len(resp.Choices) > 0 {
		completion = tokens.EstimateText(resp.Choices[0].Message.Content)
	}
	return openai.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
}
