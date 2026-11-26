package agent

import (
	"context"
	"errors"
	"sync"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

const (
	backendAgy     = "agy"
	backendCopilot = "copilot"
)

var errUnknownBackend = errors.New("unknown backend: must be \"agy\" or \"copilot\"")

// MultiRunner routes Execute/Cancel/IsRunning to whichever backend is currently active.
type MultiRunner struct {
	agy     domain.AgentRunner
	copilot domain.AgentRunner

	mu     sync.RWMutex
	active string // "agy" or "copilot"
}

// NewMultiRunner creates a MultiRunner with agy as the default active backend.
func NewMultiRunner(agy, copilot domain.AgentRunner) *MultiRunner {
	return &MultiRunner{
		agy:     agy,
		copilot: copilot,
		active:  backendAgy,
	}
}

// SetBackend switches the active backend. Returns an error for unknown names.
func (m *MultiRunner) SetBackend(name string) error {
	if name != backendAgy && name != backendCopilot {
		return errUnknownBackend
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = name
	return nil
}

// GetBackend returns the name of the currently active backend.
func (m *MultiRunner) GetBackend() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active
}

// Execute delegates to the active backend runner.
func (m *MultiRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	return m.current().Execute(ctx, opts)
}

// GetUsage delegates to the active backend runner.
func (m *MultiRunner) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	return m.current().GetUsage(ctx)
}

// GetAvailableModels delegates to the active backend runner.
func (m *MultiRunner) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return m.current().GetAvailableModels(ctx)
}

// RefreshAvailableModels delegates to the active backend runner.
func (m *MultiRunner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return m.current().RefreshAvailableModels(ctx)
}

// CancelCurrent delegates to the active backend runner.
func (m *MultiRunner) CancelCurrent() bool {
	return m.current().CancelCurrent()
}

// IsRunning delegates to the active backend runner.
func (m *MultiRunner) IsRunning() bool {
	return m.current().IsRunning()
}

func (m *MultiRunner) current() domain.AgentRunner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.active == backendCopilot {
		return m.copilot
	}
	return m.agy
}
