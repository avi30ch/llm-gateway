package circuit

import (
	"sync"
	"time"
)

type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	default:
		return "closed"
	}
}

type breaker struct {
	failures     int
	state        State
	openedAt     time.Time
	halfOpenBusy bool
}

// Registry is a per-process circuit breaker keyed by provider and region.
// Each gateway replica tracks its own failures. That is enough to stop a
// replica from hammering a provider that is already returning errors.
type Registry struct {
	mu        sync.Mutex
	threshold int
	openFor   time.Duration
	now       func() time.Time
	items     map[string]*breaker
}

func NewRegistry(threshold int, openFor time.Duration) *Registry {
	if threshold < 1 {
		threshold = 5
	}
	if openFor <= 0 {
		openFor = 15 * time.Second
	}
	return &Registry{
		threshold: threshold,
		openFor:   openFor,
		now:       time.Now,
		items:     make(map[string]*breaker),
	}
}

func Key(provider, region string) string {
	if region == "" {
		return provider
	}
	return provider + "|" + region
}

func (r *Registry) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.get(key)
	switch b.state {
	case Open:
		if r.now().Sub(b.openedAt) >= r.openFor {
			b.state = HalfOpen
			b.halfOpenBusy = true
			return true
		}
		return false
	case HalfOpen:
		if b.halfOpenBusy {
			return false
		}
		b.halfOpenBusy = true
		return true
	default:
		return true
	}
}

func (r *Registry) Success(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.get(key)
	b.failures = 0
	b.state = Closed
	b.halfOpenBusy = false
}

func (r *Registry) Failure(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.get(key)
	b.halfOpenBusy = false
	if b.state == HalfOpen {
		b.state = Open
		b.openedAt = r.now()
		return
	}
	b.failures++
	if b.failures >= r.threshold {
		b.state = Open
		b.openedAt = r.now()
	}
}

func (r *Registry) State(key string) State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.get(key).state
}

func (r *Registry) get(key string) *breaker {
	b, ok := r.items[key]
	if !ok {
		b = &breaker{state: Closed}
		r.items[key] = b
	}
	return b
}
