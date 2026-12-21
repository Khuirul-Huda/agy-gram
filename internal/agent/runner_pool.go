package agent

import (
	"context"
	"sync"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// RunnerFactory creates a fresh runner for one topic.
type RunnerFactory func() domain.AgentRunner

// RunnerPool keeps one runner per topic so a busy topic no longer blocks the
// others, and caps how many turns run at the same time across all topics.
//
// A topic's runner is usually an AgentRouter, so each topic can use its own agent.
// As a domain.AgentRunner itself it acts on the whole pool: Execute, usage and
// model calls go to the default topic, IsRunning reports any running turn and
// CancelCurrent stops every turn (used on shutdown).
type RunnerPool struct {
	factory RunnerFactory
	slots   chan struct{} // nil means no cap

	mu      sync.Mutex
	runners map[string]*limitedRunner
}

// NewRunnerPool creates a pool. maxConcurrent <= 0 means no cap.
func NewRunnerPool(factory RunnerFactory, maxConcurrent int) *RunnerPool {
	p := &RunnerPool{
		factory: factory,
		runners: make(map[string]*limitedRunner),
	}
	if maxConcurrent > 0 {
		p.slots = make(chan struct{}, maxConcurrent)
	}
	return p
}

// ForTopic returns the runner for a topic key, creating it on first use.
func (p *RunnerPool) ForTopic(key string) domain.AgentRunner {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.runners[key]; ok {
		return r
	}
	inner := p.factory()
	r := &limitedRunner{AgentRunner: inner, slots: p.slots}
	p.runners[key] = r
	return r
}

func (p *RunnerPool) all() []*limitedRunner {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*limitedRunner, 0, len(p.runners))
	for _, r := range p.runners {
		out = append(out, r)
	}
	return out
}

// Execute runs on the default topic runner.
func (p *RunnerPool) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	return p.ForTopic("").Execute(ctx, opts)
}

// GetUsage asks the default topic runner.
func (p *RunnerPool) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	return p.ForTopic("").GetUsage(ctx)
}

// GetAvailableModels asks the default topic runner.
func (p *RunnerPool) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return p.ForTopic("").GetAvailableModels(ctx)
}

// RefreshAvailableModels asks the default topic runner.
func (p *RunnerPool) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return p.ForTopic("").RefreshAvailableModels(ctx)
}

// CancelCurrent stops every running turn in every topic.
func (p *RunnerPool) CancelCurrent() bool {
	cancelled := false
	for _, r := range p.all() {
		if r.IsRunning() && r.CancelCurrent() {
			cancelled = true
		}
	}
	return cancelled
}

// IsRunning reports whether any topic has a running turn.
func (p *RunnerPool) IsRunning() bool {
	for _, r := range p.all() {
		if r.IsRunning() {
			return true
		}
	}
	return false
}

// limitedRunner takes a pool slot for the length of each turn.
type limitedRunner struct {
	domain.AgentRunner
	slots chan struct{}
}

func (l *limitedRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	if l.slots != nil {
		if l.AgentRunner.IsRunning() {
			return "", domain.ErrAgentBusy
		}
		select {
		case l.slots <- struct{}{}:
			defer func() { <-l.slots }()
		default:
			return "", domain.ErrTooManyTurns
		}
	}
	return l.AgentRunner.Execute(ctx, opts)
}

// ForAgent passes through to a topic's AgentRouter (for model and usage calls;
// turns still go through Execute so they take a slot).
func (l *limitedRunner) ForAgent(name string) domain.AgentRunner {
	if r, ok := l.AgentRunner.(domain.AgentRouter); ok {
		return r.ForAgent(name)
	}
	return l.AgentRunner
}

// Agents passes through to a topic's AgentRouter; nil when the topic has a single runner.
func (l *limitedRunner) Agents() []domain.AgentInfo {
	if r, ok := l.AgentRunner.(domain.AgentRouter); ok {
		return r.Agents()
	}
	return nil
}
