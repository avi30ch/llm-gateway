package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
)

// Bedrock talks to Anthropic Claude on AWS Bedrock.
// In mock mode it uses a local HTTP stand-in with the same invoke path.
type Bedrock struct {
	name       string
	mockBase   string
	httpClient *http.Client
	awsClients map[string]*bedrockruntime.Client
	mu         sync.Mutex
	timeout    time.Duration
	useMock    bool
}

func NewBedrock(mockBase string, timeout time.Duration, useMock bool) *Bedrock {
	return &Bedrock{
		name:       "bedrock",
		mockBase:   strings.TrimRight(mockBase, "/"),
		httpClient: &http.Client{Timeout: timeout},
		awsClients: make(map[string]*bedrockruntime.Client),
		timeout:    timeout,
		useMock:    useMock,
	}
}

func (c *Bedrock) Name() string { return c.name }

type anthropicRequest struct {
	AnthropicVersion string    `json:"anthropic_version"`
	MaxTokens        int       `json:"max_tokens"`
	Messages         []Message `json:"messages"`
	Temperature      *float64  `json:"temperature,omitempty"`
	TopP             *float64  `json:"top_p,omitempty"`
	System           string    `json:"system,omitempty"`
}

type anthropicResponse struct {
	ID      string `json:"id"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func (c *Bedrock) Chat(ctx context.Context, target Target, req ChatRequest) (*ChatResponse, error) {
	payload, err := toAnthropic(req)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if c.useMock {
		raw, err = c.invokeMock(ctx, target, payload)
	} else {
		raw, err = c.invokeAWS(ctx, target, payload)
	}
	if err != nil {
		return nil, err
	}
	return fromAnthropic(target.Model, raw)
}

func (c *Bedrock) ChatStream(ctx context.Context, target Target, req ChatRequest, onDelta func(StreamDelta) error) (*ChatResponse, error) {
	// Convert a completed Bedrock response into OpenAI-style stream chunks.
	// Real token streaming from Bedrock uses a different event protocol; this
	// keeps the client contract OpenAI-compatible without dropping usage data.
	resp, err := c.Chat(ctx, target, req)
	if err != nil {
		return nil, err
	}
	content := ContentOf(resp)
	if onDelta != nil {
		if err := onDelta(StreamDelta{Content: content}); err != nil {
			return nil, err
		}
		if err := onDelta(StreamDelta{FinishReason: "stop", Usage: &resp.Usage}); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

func (c *Bedrock) invokeMock(ctx context.Context, target Target, payload []byte) ([]byte, error) {
	url := fmt.Sprintf("%s/model/%s/invoke", c.mockBase, target.Model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if target.Region != "" {
		httpReq.Header.Set("X-Mock-Region", target.Region)
	}
	res, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, &Error{Status: http.StatusGatewayTimeout, Retryable: true, Message: err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode >= 300 {
		return nil, &Error{Status: res.StatusCode, Retryable: RetryableStatus(res.StatusCode), Message: fmt.Sprintf("bedrock mock status %d: %s", res.StatusCode, truncate(raw))}
	}
	return raw, nil
}

func (c *Bedrock) invokeAWS(ctx context.Context, target Target, payload []byte) ([]byte, error) {
	client, err := c.clientFor(ctx, target.Region)
	if err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Retryable: true, Message: err.Error()}
	}
	out, err := client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
		ModelId:     aws.String(target.Model),
		ContentType: aws.String("application/json"),
		Accept:      aws.String("application/json"),
		Body:        payload,
	})
	if err != nil {
		msg := err.Error()
		retryable := strings.Contains(strings.ToLower(msg), "throttl") || strings.Contains(strings.ToLower(msg), "timeout") || strings.Contains(msg, "500")
		status := http.StatusBadGateway
		if strings.Contains(strings.ToLower(msg), "throttl") {
			status = http.StatusTooManyRequests
		}
		return nil, &Error{Status: status, Retryable: retryable, Message: msg}
	}
	return out.Body, nil
}

func (c *Bedrock) clientFor(ctx context.Context, region string) (*bedrockruntime.Client, error) {
	if region == "" {
		region = "us-east-1"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if client, ok := c.awsClients[region]; ok {
		return client, nil
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	client := bedrockruntime.NewFromConfig(cfg)
	c.awsClients[region] = client
	return client, nil
}

func toAnthropic(req ChatRequest) ([]byte, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 256
	}
	out := anthropicRequest{
		AnthropicVersion: "bedrock-2023-05-31",
		MaxTokens:        maxTokens,
		Temperature:      req.Temperature,
		TopP:             req.TopP,
	}
	for _, m := range req.Messages {
		if m.Role == "system" {
			if out.System != "" {
				out.System += "\n"
			}
			out.System += m.Content
			continue
		}
		role := m.Role
		if role != "assistant" {
			role = "user"
		}
		out.Messages = append(out.Messages, Message{Role: role, Content: m.Content})
	}
	if len(out.Messages) == 0 {
		out.Messages = []Message{{Role: "user", Content: ""}}
	}
	return json.Marshal(out)
}

func fromAnthropic(model string, raw []byte) (*ChatResponse, error) {
	var parsed anthropicResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Retryable: true, Message: "bedrock decode: " + err.Error()}
	}
	var content strings.Builder
	for _, part := range parsed.Content {
		if part.Type == "text" || part.Type == "" {
			content.WriteString(part.Text)
		}
	}
	usage := Usage{
		PromptTokens:     parsed.Usage.InputTokens,
		CompletionTokens: parsed.Usage.OutputTokens,
		TotalTokens:      parsed.Usage.InputTokens + parsed.Usage.OutputTokens,
	}
	resp := NewChatResponse(model, content.String(), usage)
	if parsed.ID != "" {
		resp.ID = parsed.ID
	}
	return resp, nil
}
