package agent

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

const defaultModelsCacheTTL = 30 * time.Minute

var ansiEscapeRegex = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// Fallback models if agy models CLI is unreachable or errors.
var fallbackModels = []domain.ModelInfo{
	{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
	{ID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)"},
	{ID: "gemini-3.8-flash-high", Name: "Gemini 3.8 Flash (High)"},
	{ID: "gemini-3.8-flash-medium", Name: "Gemini 3.8 Flash (Medium)"},
	{ID: "gemini-3.8-flash-low", Name: "Gemini 3.8 Flash (Low)"},
	{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6 (Thinking)"},
	{ID: "claude-opus-4-6-thinking", Name: "Claude Opus 4.6 (Thinking)"},
	{ID: "gpt-oss-120b-medium", Name: "GPT-OSS 120B (Medium)"},
}

// GetAvailableModels returns cached available models or fetches them from CLI if expired.
func (r *Runner) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	r.modelsMu.RLock()
	if time.Now().Before(r.modelsExpireAt) && len(r.cachedModels) > 0 {
		cached := make([]domain.ModelInfo, len(r.cachedModels))
		copy(cached, r.cachedModels)
		r.modelsMu.RUnlock()
		return cached, nil
	}
	r.modelsMu.RUnlock()

	return r.RefreshAvailableModels(ctx)
}

// RefreshAvailableModels queries 'agy models' from CLI, updates cache, and returns the models.
func (r *Runner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, r.binPath, "models")
	cmd.Dir = r.workingDir
	cmd.Env = filterProxyEnv()

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		r.modelsMu.RLock()
		if len(r.cachedModels) > 0 {
			cached := make([]domain.ModelInfo, len(r.cachedModels))
			copy(cached, r.cachedModels)
			r.modelsMu.RUnlock()
			return cached, nil
		}
		r.modelsMu.RUnlock()
		return fallbackModels, fmt.Errorf("failed to fetch models from agy: %w", err)
	}

	parsed := parseModelsOutput(stdoutBuf.String())
	if len(parsed) == 0 {
		return fallbackModels, nil
	}

	r.modelsMu.Lock()
	r.cachedModels = parsed
	r.modelsExpireAt = time.Now().Add(defaultModelsCacheTTL)
	r.modelsMu.Unlock()

	return parsed, nil
}

// parseModelsOutput extracts model ID and display name from the CLI text output.
func parseModelsOutput(raw string) []domain.ModelInfo {
	lines := strings.Split(raw, "\n")
	var result []domain.ModelInfo

	for _, line := range lines {
		cleanLine := strings.TrimSpace(ansiEscapeRegex.ReplaceAllString(line, ""))
		if cleanLine == "" || strings.HasPrefix(strings.ToLower(cleanLine), "fetching") {
			continue
		}

		fields := strings.Fields(cleanLine)
		if len(fields) < 2 {
			continue
		}

		id := fields[0]
		name := strings.TrimSpace(cleanLine[len(id):])
		if id != "" && name != "" {
			result = append(result, domain.ModelInfo{
				ID:   id,
				Name: name,
			})
		}
	}

	return result
}
