package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
)

var (
	ErrRetryable = errors.New("retryable provider error")
	ErrTimeout   = errors.New("provider timeout")
)

type Call struct {
	Model  string
	Region string
	Req    openai.ChatRequest
}

type Result struct {
	Response openai.ChatResponse
	Raw      []byte
}

type StreamWriter interface {
	WriteChunk(chunk openai.StreamChunk) error
	WriteDone() error
}

type Provider interface {
	Name() string
	Complete(ctx context.Context, call Call) (Result, error)
	Stream(ctx context.Context, call Call, w StreamWriter) (openai.Usage, error)
}

type HTTPError struct {
	Status  int
	Body    string
	Message string
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("provider HTTP %d: %s", e.Status, e.Body)
}

func (e *HTTPError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRetryable) || errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Retryable()
	}
	return false
}
