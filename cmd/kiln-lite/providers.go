package main

import (
	"fmt"
	"strings"

	"github.com/sandeep2194/kiln-lite/internal/llm"
	"github.com/sandeep2194/kiln-lite/internal/llm/anthropic"
	"github.com/sandeep2194/kiln-lite/internal/llm/openai"
)

// providerSettings is everything needed to build the provider chain.
type providerSettings struct {
	order          []string // provider names, primary first
	anthropicModel string
	openaiModel    string
}

// buildProvider assembles the configured providers into one, falling back in
// order. Credentials come from the environment through getenv.
func buildProvider(s providerSettings, getenv func(string) string, onFallback func(string, error)) (llm.Provider, error) {
	var chain []llm.Provider
	for _, name := range s.order {
		switch name {
		case "anthropic":
			p, err := anthropic.New(anthropic.Config{
				APIKey: getenv("ANTHROPIC_API_KEY"), Model: s.anthropicModel, BaseURL: getenv("ANTHROPIC_BASE_URL"),
			})
			if err != nil {
				return nil, fmt.Errorf("configure anthropic: %w (set ANTHROPIC_API_KEY and -anthropic-model / ANTHROPIC_MODEL)", err)
			}
			chain = append(chain, p)
		case "openai":
			p, err := openai.New(openai.Config{
				APIKey: getenv("OPENAI_API_KEY"), Model: s.openaiModel, BaseURL: getenv("OPENAI_BASE_URL"),
			})
			if err != nil {
				return nil, fmt.Errorf("configure openai: %w (set OPENAI_API_KEY or OPENAI_BASE_URL, and -openai-model / OPENAI_MODEL)", err)
			}
			chain = append(chain, p)
		default:
			return nil, fmt.Errorf("unknown provider %q (want anthropic or openai)", name)
		}
	}
	if len(chain) == 0 {
		return nil, fmt.Errorf("no providers configured")
	}
	if len(chain) == 1 {
		return chain[0], nil
	}
	f, err := llm.NewFallback(chain...)
	if err != nil {
		return nil, err
	}
	f.OnFallback = onFallback
	return f, nil
}

// defaultOrder lists the providers that have credentials, Anthropic first. An
// OpenAI-compatible endpoint counts as configured when its base URL is set,
// since local servers need no key.
func defaultOrder(getenv func(string) string) []string {
	var order []string
	if getenv("ANTHROPIC_API_KEY") != "" {
		order = append(order, "anthropic")
	}
	if getenv("OPENAI_API_KEY") != "" || getenv("OPENAI_BASE_URL") != "" {
		order = append(order, "openai")
	}
	return order
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
