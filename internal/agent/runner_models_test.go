package agent

import (
	"context"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

func TestParseModelsOutput(t *testing.T) {
	raw := `Fetching available models...
gemini-4-hydrogen-high	Gemini 4 Hydrogen (High)
gemini-4-hydrogen-xhigh	Gemini 4 Hydrogen (XHigh)
gemini-3.8-flash-high   Gemini 3.8 Flash (High)
claude-sonnet-4-6	Claude Sonnet 4.6 (Thinking)
gpt-oss-120b-medium	GPT-OSS 120B (Medium)
invalid_single_field
`

	models := parseModelsOutput(raw)
	if len(models) != 5 {
		t.Fatalf("expected 5 models, got %d", len(models))
	}

	expected := []domain.ModelInfo{
		{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
		{ID: "gemini-4-hydrogen-xhigh", Name: "Gemini 4 Hydrogen (XHigh)"},
		{ID: "gemini-3.8-flash-high", Name: "Gemini 3.8 Flash (High)"},
		{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6 (Thinking)"},
		{ID: "gpt-oss-120b-medium", Name: "GPT-OSS 120B (Medium)"},
	}

	for i, exp := range expected {
		if models[i].ID != exp.ID || models[i].Name != exp.Name {
			t.Errorf("at index %d: expected %+v, got %+v", i, exp, models[i])
		}
	}
}

func TestParseModelsOutput_WithAnsiCodes(t *testing.T) {
	raw := "\x1b[32mgemini-4-hydrogen-high\x1b[0m\t\x1b[1mGemini 4 Hydrogen (High)\x1b[0m\n"
	models := parseModelsOutput(raw)
	if len(models) != 1 {
		t.Fatalf("expected 1 model, got %d", len(models))
	}
	if models[0].ID != "gemini-4-hydrogen-high" {
		t.Errorf("expected ID 'gemini-4-hydrogen-high', got %q", models[0].ID)
	}
	if models[0].Name != "Gemini 4 Hydrogen (High)" {
		t.Errorf("expected Name 'Gemini 4 Hydrogen (High)', got %q", models[0].Name)
	}
}

func TestRunner_GetAvailableModels_Cache(t *testing.T) {
	r := NewRunner("/non/existent/agy", "/tmp", 5*time.Second)

	// Pre-populate cache
	r.cachedModels = []domain.ModelInfo{
		{ID: "cached-model", Name: "Cached Model Display"},
	}
	r.modelsExpireAt = time.Now().Add(10 * time.Minute)

	ctx := context.Background()
	models, err := r.GetAvailableModels(ctx)
	if err != nil {
		t.Fatalf("expected no error from cache, got: %v", err)
	}

	if len(models) != 1 || models[0].ID != "cached-model" {
		t.Fatalf("expected cached model, got: %+v", models)
	}
}

func TestRunner_RefreshAvailableModels_FallbackOnError(t *testing.T) {
	r := NewRunner("/non/existent/bin/path", "/tmp", 5*time.Second)

	ctx := context.Background()
	models, err := r.RefreshAvailableModels(ctx)
	if err == nil {
		t.Fatal("expected error from non-existent binary, got nil")
	}

	if len(models) == 0 {
		t.Fatal("expected fallback models on error, got empty slice")
	}

	if models[0].ID != fallbackModels[0].ID {
		t.Errorf("expected first fallback model %s, got %s", fallbackModels[0].ID, models[0].ID)
	}
}
