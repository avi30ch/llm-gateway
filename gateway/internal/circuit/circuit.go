package circuit

import (
	"sync"
	"time"
)

type state int

const (
	closed state = iota
	open
	halfOpen
)

type breaker struct {
	failures     int
	state        state
	openedAt     time.Time
	halfOpenUsed bool
}

// Group is a per-target circuit breaker. State is local to one gateway replica.
type Group struct {
	mu        sync.Mutex
	threshold int
	openFor   time.Duration
	now       func() time.Time
	breakers  map[string]*breaker
}

func NewGroup(threshold int, openFor time.Duration) *Group {
	if threshold < 1 {
		threshold = 5
	}
	if openFor <= 0 {
		openFor = 15 * time.Second
	}
	return &Group{
		threshold: threshold,
		openFor:   openFor,
		now:       time.Now,
		breakers:  make(map[string]*breaker),
	}
}

func (g *Group) Allow(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.get(key)
	switch b.state {
	case closed:
		return true
	case open:
		if g.now().Sub(b.openedAt) >= g.openFor {
			b.state = halfOpen
			b.halfOpenUsed = true
			return true
		}
		return false
	case halfOpen:
		if b.halfOpenUsed {
			return false
		}
		b.halfOpenUsed = true
		return true
	default:
		return true
	}
}

func (g *Group) Success(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.get(key)
	b.failures = 0
	b.state = closed
	b.halfOpenUsed = false
}

func (g *Group) Failure(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.get(key)
	b.failures++
	if b.state == halfOpen || b.failures >= g.threshold {
		b.state = open
		b.openedAt = g.now()
		b.halfOpenUsed = false
	}
}

func (g *Group) IsOpen(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.get(key)
	if b.state == open && g.now().Sub(b.openedAt) >= g.openFor {
		return false
	}
	return b.state == open
}

func (g *Group) get(key string) *breaker {
	b, ok := g.breakers[key]
	if !ok {
		b = &breaker{}
		g.breakers[key] = b
	}
	return b
}
