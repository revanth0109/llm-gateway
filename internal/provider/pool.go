package provider

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/revanth0109/llm-gateway/internal/llm"
)

// Pool spreads requests over several provider clients, for example one client
// per API key. It rotates the start key for each request and tries the next key
// when a call fails with a retryable error. A fatal client error stops at once.
type Pool struct {
	name      string
	providers []Provider
	next      atomic.Uint64
}

func NewPool(name string, providers ...Provider) *Pool {
	return &Pool{name: name, providers: providers}
}

func (p *Pool) Do(ctx context.Context, req *llm.ChatRequest, model string) (*Result, error) {
	if len(p.providers) == 0 {
		return nil, &Error{Provider: p.name, Message: "no provider clients configured"}
	}
	start := int(p.next.Add(1)-1) % len(p.providers)
	var lastErr error
	for i := range p.providers {
		idx := (start + i) % len(p.providers)
		res, err := p.providers[idx].Do(ctx, req, model)
		if err == nil {
			return res, nil
		}
		lastErr = err
		var pe *Error
		if errors.As(err, &pe) && pe.Fatal() {
			return nil, err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}
