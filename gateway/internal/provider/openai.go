package provider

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
)

type OpenAI struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	name       string
}

func NewOpenAI(name, baseURL, apiKey string, timeout time.Duration) *OpenAI {
	return &OpenAI{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		name:    name,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *OpenAI) Name() string { return c.name }

func (c *OpenAI) Chat(ctx context.Context, target Target, req ChatRequest) (*ChatResponse, error) {
	req.Model = target.Model
	req.Stream = false
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.headers(httpReq)
	res, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, &Error{Status: http.StatusGatewayTimeout, Retryable: true, Message: err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode >= 300 {
		return nil, &Error{Status: res.StatusCode, Retryable: RetryableStatus(res.StatusCode), Message: fmt.Sprintf("openai status %d: %s", res.StatusCode, truncate(raw))}
	}
	var out ChatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Retryable: true, Message: "openai decode: " + err.Error()}
	}
	if out.Object == "" {
		out.Object = "chat.completion"
	}
	return &out, nil
}

func (c *OpenAI) ChatStream(ctx context.Context, target Target, req ChatRequest, onDelta func(StreamDelta) error) (*ChatResponse, error) {
	req.Model = target.Model
	req.Stream = true
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.headers(httpReq)
	res, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, &Error{Status: http.StatusGatewayTimeout, Retryable: true, Message: err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return nil, &Error{Status: res.StatusCode, Retryable: RetryableStatus(res.StatusCode), Message: fmt.Sprintf("openai status %d: %s", res.StatusCode, truncate(raw))}
	}

	var content strings.Builder
	var usage Usage
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
		delta := StreamDelta{}
		if len(chunk.Choices) > 0 {
			delta.Content = chunk.Choices[0].Delta.Content
			if chunk.Choices[0].FinishReason != nil {
				delta.FinishReason = *chunk.Choices[0].FinishReason
			}
		}
		if delta.Content != "" {
			content.WriteString(delta.Content)
		}
		if onDelta != nil {
			if err := onDelta(delta); err != nil {
				return nil, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Retryable: true, Message: err.Error()}
	}
	return NewChatResponse(target.Model, content.String(), usage), nil
}

func (c *OpenAI) headers(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
}

func truncate(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300]
	}
	return s
}
