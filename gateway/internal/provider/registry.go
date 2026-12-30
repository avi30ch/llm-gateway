package provider

import (
	"fmt"
	"time"
)

type Registry struct {
	clients map[string]Client
}

func NewRegistry(clients ...Client) *Registry {
	r := &Registry{clients: make(map[string]Client)}
	for _, c := range clients {
		r.clients[c.Name()] = c
	}
	return r
}

func (r *Registry) Get(name string) (Client, error) {
	c, ok := r.clients[name]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", name)
	}
	return c, nil
}

func Build(useMock bool, openaiBase, openaiKey, mockOpenAI, mockBedrock string, timeout time.Duration) *Registry {
	if useMock {
		return NewRegistry(
			NewOpenAI("openai", mockOpenAI, "", timeout),
			NewBedrock(mockBedrock, timeout, true),
		)
	}
	return NewRegistry(
		NewOpenAI("openai", openaiBase, openaiKey, timeout),
		NewBedrock(mockBedrock, timeout, false),
	)
}
