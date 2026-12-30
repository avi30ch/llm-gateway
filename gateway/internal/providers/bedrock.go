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
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

type Bedrock struct {
	mockBase string
	region   string
	client   *http.Client
	aws      map[string]*bedrockruntime.Client
	timeout  time.Duration
}

type claudeRequest struct {
	AnthropicVersion string           `json:"anthropic_version"`
	MaxTokens        int              `json:"max_tokens"`
	Messages         []openai.Message `json:"messages"`
	System           string           `json:"system,omitempty"`
	Temperature      *float64         `json:"temperature,omitempty"`
	TopP             *float64         `json:"top_p,omitempty"`
}

type claudeResponse struct {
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

func NewBedrock(mockBase, region string, timeout time.Duration, live bool) (*Bedrock, error) {
	b := &Bedrock{
		mockBase: strings.TrimRight(mockBase, "/"),
		region:   region,
		client:   &http.Client{Timeout: timeout},
		aws:      make(map[string]*bedrockruntime.Client),
		timeout:  timeout,
	}
	if live {
		if err := b.ensureAWS(context.Background(), region); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (p *Bedrock) Name() string { return "bedrock" }

func (p *Bedrock) Complete(ctx context.Context, call Call) (Result, error) {
	if p.mockBase != "" {
		return p.completeMock(ctx, call)
	}
	return p.completeLive(ctx, call)
}

func (p *Bedrock) Stream(ctx context.Context, call Call, w StreamWriter) (openai.Usage, error) {
	if p.mockBase != "" {
		return p.streamMock(ctx, call, w)
	}
	return p.streamLive(ctx, call, w)
}

func (p *Bedrock) completeMock(ctx context.Context, call Call) (Result, error) {
	body, err := json.Marshal(toClaude(call))
	if err != nil {
		return Result{}, err
	}
	url := fmt.Sprintf("%s/model/%s/invoke", p.mockBase, call.Model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if call.Region != "" {
		req.Header.Set("X-Mock-Region", call.Region)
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
		return Result{}, &HTTPError{Status: resp.StatusCode, Body: string(raw), Message: fmt.Sprintf("bedrock mock status %d", resp.StatusCode)}
	}
	return claudeToOpenAI(call, raw)
}

func (p *Bedrock) completeLive(ctx context.Context, call Call) (Result, error) {
	region := call.Region
	if region == "" {
		region = p.region
	}
	if err := p.ensureAWS(ctx, region); err != nil {
		return Result{}, err
	}
	payload, err := json.Marshal(toClaude(call))
	if err != nil {
		return Result{}, err
	}
	out, err := p.aws[region].InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
		ModelId:     aws.String(call.Model),
		ContentType: aws.String("application/json"),
		Accept:      aws.String("application/json"),
		Body:        payload,
	})
	if err != nil {
		return Result{}, mapAWSError(err)
	}
	return claudeToOpenAI(call, out.Body)
}

func (p *Bedrock) streamMock(ctx context.Context, call Call, w StreamWriter) (openai.Usage, error) {
	body, err := json.Marshal(toClaude(call))
	if err != nil {
		return openai.Usage{}, err
	}
	url := fmt.Sprintf("%s/model/%s/invoke-with-response-stream", p.mockBase, call.Model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return openai.Usage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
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
		return openai.Usage{}, &HTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	return readClaudeSSE(call, resp.Body, w)
}

func (p *Bedrock) streamLive(ctx context.Context, call Call, w StreamWriter) (openai.Usage, error) {
	region := call.Region
	if region == "" {
		region = p.region
	}
	if err := p.ensureAWS(ctx, region); err != nil {
		return openai.Usage{}, err
	}
	payload, err := json.Marshal(toClaude(call))
	if err != nil {
		return openai.Usage{}, err
	}
	out, err := p.aws[region].InvokeModelWithResponseStream(ctx, &bedrockruntime.InvokeModelWithResponseStreamInput{
		ModelId:     aws.String(call.Model),
		ContentType: aws.String("application/json"),
		Accept:      aws.String("application/json"),
		Body:        payload,
	})
	if err != nil {
		return openai.Usage{}, mapAWSError(err)
	}
	stream := out.GetStream()
	defer func() { _ = stream.Close() }()

	id := "chatcmpl-bedrock"
	created := time.Now().Unix()
	var output strings.Builder
	usage := openai.Usage{}
	roleSent := false

	for event := range stream.Events() {
		switch v := event.(type) {
		case *types.ResponseStreamMemberChunk:
			var payload map[string]any
			if err := json.Unmarshal(v.Value.Bytes, &payload); err != nil {
				continue
			}
			typ, _ := payload["type"].(string)
			switch typ {
			case "content_block_delta":
				delta, _ := payload["delta"].(map[string]any)
				text, _ := delta["text"].(string)
				if text == "" {
					continue
				}
				output.WriteString(text)
				chunk := openai.StreamChunk{
					ID: id, Object: "chat.completion.chunk", Created: created, Model: call.Req.Model,
					Choices: []openai.StreamChoice{{Index: 0, Delta: openai.StreamDelta{Content: text}}},
				}
				if !roleSent {
					chunk.Choices[0].Delta.Role = "assistant"
					roleSent = true
				}
				if err := w.WriteChunk(chunk); err != nil {
					return usage, err
				}
			case "message_stop", "message_delta":
				if u, ok := payload["usage"].(map[string]any); ok {
					usage.CompletionTokens = intFrom(u["output_tokens"])
				}
				if msg, ok := payload["amazon-bedrock-invocationMetrics"].(map[string]any); ok {
					usage.PromptTokens = intFrom(msg["inputTokenCount"])
					usage.CompletionTokens = intFrom(msg["outputTokenCount"])
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return usage, mapAWSError(err)
	}
	finish := "stop"
	_ = w.WriteChunk(openai.StreamChunk{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: call.Req.Model,
		Choices: []openai.StreamChoice{{Index: 0, FinishReason: &finish}},
	})
	if err := w.WriteDone(); err != nil {
		return usage, err
	}
	if usage.TotalTokens == 0 {
		if usage.PromptTokens == 0 {
			usage.PromptTokens = tokens.EstimateMessages(call.Req.Messages)
		}
		if usage.CompletionTokens == 0 {
			usage.CompletionTokens = tokens.EstimateText(output.String())
		}
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage, nil
}

func (p *Bedrock) ensureAWS(ctx context.Context, region string) error {
	if p.aws[region] != nil {
		return nil
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return err
	}
	p.aws[region] = bedrockruntime.NewFromConfig(cfg)
	return nil
}

func toClaude(call Call) claudeRequest {
	maxTokens := 256
	if call.Req.MaxTokens != nil && *call.Req.MaxTokens > 0 {
		maxTokens = *call.Req.MaxTokens
	}
	var system []string
	var messages []openai.Message
	for _, m := range call.Req.Messages {
		if m.Role == "system" {
			system = append(system, m.Content)
			continue
		}
		role := m.Role
		if role != "assistant" {
			role = "user"
		}
		messages = append(messages, openai.Message{Role: role, Content: m.Content})
	}
	if len(messages) == 0 {
		messages = []openai.Message{{Role: "user", Content: ""}}
	}
	return claudeRequest{
		AnthropicVersion: "bedrock-2023-05-31",
		MaxTokens:        maxTokens,
		Messages:         messages,
		System:           strings.Join(system, "\n"),
		Temperature:      call.Req.Temperature,
		TopP:             call.Req.TopP,
	}
}

func claudeToOpenAI(call Call, raw []byte) (Result, error) {
	var claude claudeResponse
	if err := json.Unmarshal(raw, &claude); err != nil {
		return Result{}, fmt.Errorf("decode claude response: %w", err)
	}
	text := ""
	for _, c := range claude.Content {
		if c.Type == "text" || c.Type == "" {
			text += c.Text
		}
	}
	finish := "stop"
	if claude.StopReason == "max_tokens" {
		finish = "length"
	}
	usage := openai.Usage{
		PromptTokens:     claude.Usage.InputTokens,
		CompletionTokens: claude.Usage.OutputTokens,
	}
	if usage.PromptTokens == 0 {
		usage.PromptTokens = tokens.EstimateMessages(call.Req.Messages)
	}
	if usage.CompletionTokens == 0 {
		usage.CompletionTokens = tokens.EstimateText(text)
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	id := claude.ID
	if id == "" {
		id = "chatcmpl-bedrock"
	}
	resp := openai.ChatResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   call.Req.Model,
		Choices: []openai.Choice{{
			Index:        0,
			Message:      openai.Message{Role: "assistant", Content: text},
			FinishReason: finish,
		}},
		Usage: usage,
	}
	encoded, _ := json.Marshal(resp)
	return Result{Response: resp, Raw: encoded}, nil
}

func readClaudeSSE(call Call, body io.Reader, w StreamWriter) (openai.Usage, error) {
	id := "chatcmpl-bedrock"
	created := time.Now().Unix()
	var output strings.Builder
	usage := openai.Usage{}
	roleSent := false
	scanner := bufio.NewScanner(body)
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
		var payload map[string]any
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		typ, _ := payload["type"].(string)
		switch typ {
		case "content_block_delta":
			delta, _ := payload["delta"].(map[string]any)
			text, _ := delta["text"].(string)
			output.WriteString(text)
			chunk := openai.StreamChunk{
				ID: id, Object: "chat.completion.chunk", Created: created, Model: call.Req.Model,
				Choices: []openai.StreamChoice{{Index: 0, Delta: openai.StreamDelta{Content: text}}},
			}
			if !roleSent {
				chunk.Choices[0].Delta.Role = "assistant"
				roleSent = true
			}
			if err := w.WriteChunk(chunk); err != nil {
				return usage, err
			}
		case "message_delta":
			if u, ok := payload["usage"].(map[string]any); ok {
				usage.CompletionTokens = intFrom(u["output_tokens"])
			}
		case "message_start":
			if msg, ok := payload["message"].(map[string]any); ok {
				if u, ok := msg["usage"].(map[string]any); ok {
					usage.PromptTokens = intFrom(u["input_tokens"])
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return usage, err
	}
	finish := "stop"
	_ = w.WriteChunk(openai.StreamChunk{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: call.Req.Model,
		Choices: []openai.StreamChoice{{Index: 0, FinishReason: &finish}},
	})
	if err := w.WriteDone(); err != nil {
		return usage, err
	}
	if usage.PromptTokens == 0 {
		usage.PromptTokens = tokens.EstimateMessages(call.Req.Messages)
	}
	if usage.CompletionTokens == 0 {
		usage.CompletionTokens = tokens.EstimateText(output.String())
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	return usage, nil
}

func mapAWSError(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "Throttling") || strings.Contains(msg, "TooManyRequests") {
		return &HTTPError{Status: http.StatusTooManyRequests, Message: msg}
	}
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "Timeout") {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	return fmt.Errorf("%w: %v", ErrRetryable, err)
}

func intFrom(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}
