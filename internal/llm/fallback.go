package llm

import (
	"context"
	"errors"
	"fmt"
)

// Fallback tries its providers in order. It moves on only when the failure is
// worth it (rate limit, server error, auth, network) and only if the failed
// provider had not yet emitted text: replaying a half-streamed answer from a
// second provider would show the user two answers glued together.
type Fallback struct {
	providers []Provider
	// OnFallback, when set, is told about each provider that was skipped.
	OnFallback func(from string, err error)
}

// NewFallback chains providers; at least one is required.
func NewFallback(providers ...Provider) (*Fallback, error) {
	if len(providers) == 0 {
		return nil, errors.New("fallback needs at least one provider")
	}
	return &Fallback{providers: providers}, nil
}

// Name lists the chain.
func (f *Fallback) Name() string {
	s := f.providers[0].Name()
	for _, p := range f.providers[1:] {
		s += "→" + p.Name()
	}
	return s
}

// Stream implements Provider.
func (f *Fallback) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	var errs []error
	for i, p := range f.providers {
		emitted := false
		wrapped := func(s string) {
			emitted = true
			if onText != nil {
				onText(s)
			}
		}
		resp, err := p.Stream(ctx, req, wrapped)
		if err == nil {
			if resp.Provider == "" {
				resp.Provider = p.Name()
			}
			return resp, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
		if ctx.Err() != nil || emitted || !shouldFallBack(err) || i == len(f.providers)-1 {
			break
		}
		if f.OnFallback != nil {
			f.OnFallback(p.Name(), err)
		}
	}
	return nil, errors.Join(errs...)
}

func shouldFallBack(err error) bool {
	if pe, ok := errors.AsType[*Error](err); ok {
		return pe.FallbackWorthy()
	}
	return false
}
