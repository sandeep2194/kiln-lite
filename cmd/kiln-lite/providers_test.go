package main

import (
	"slices"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaultOrder(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"nothing", nil, nil},
		{"anthropic only", map[string]string{"ANTHROPIC_API_KEY": "a"}, []string{"anthropic"}},
		{"openai key only", map[string]string{"OPENAI_API_KEY": "o"}, []string{"openai"}},
		{"local endpoint without key", map[string]string{"OPENAI_BASE_URL": "http://localhost:1/v1"}, []string{"openai"}},
		{"both", map[string]string{"ANTHROPIC_API_KEY": "a", "OPENAI_API_KEY": "o"}, []string{"anthropic", "openai"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := defaultOrder(env(tt.env)); !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildProvider(t *testing.T) {
	both := map[string]string{"ANTHROPIC_API_KEY": "a", "OPENAI_API_KEY": "o"}
	tests := []struct {
		name     string
		s        providerSettings
		env      map[string]string
		wantName string
		wantErr  string
	}{
		{"single", providerSettings{order: []string{"anthropic"}, anthropicModel: "m"}, both, "anthropic", ""},
		{"chain", providerSettings{order: []string{"anthropic", "openai"}, anthropicModel: "m", openaiModel: "n"}, both, "anthropic→openai", ""},
		{"order respected", providerSettings{order: []string{"openai", "anthropic"}, anthropicModel: "m", openaiModel: "n"}, both, "openai→anthropic", ""},
		{"missing model", providerSettings{order: []string{"anthropic"}}, both, "", "anthropic"},
		{"missing key", providerSettings{order: []string{"anthropic"}, anthropicModel: "m"}, nil, "", "ANTHROPIC_API_KEY"},
		{"unknown provider", providerSettings{order: []string{"nope"}}, both, "", "unknown provider"},
		{"none", providerSettings{}, both, "", "no providers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := buildProvider(tt.s, env(tt.env), nil)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || p.Name() != tt.wantName {
				t.Fatalf("name %v err %v, want %q", p, err, tt.wantName)
			}
		})
	}
}

func TestSplitList(t *testing.T) {
	if got := splitList(" anthropic, ,openai,"); !slices.Equal(got, []string{"anthropic", "openai"}) {
		t.Errorf("got %v", got)
	}
}
