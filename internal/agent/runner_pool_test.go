package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// blockingRunner stays "running" until release is closed.
type blockingRunner struct {
	mu        sync.Mutex
	running   bool
	release   chan struct{}
	cancelled bool
	backend   string
}

func newBlockingRunner() *blockingRunner { return &blockingRunner{release: make(chan struct{})} }

func (b *blockingRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return "", domain.ErrAgentBusy
	}
	b.running = true
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.running = false; b.mu.Unlock() }()
	<-b.release
	return "ok:" + opts.Prompt, nil
}
func (b *blockingRunner) GetUsage(context.Context) (*domain.QuotaInfo, error) { return nil, nil }
func (b *blockingRunner) GetAvailableModels(context.Context) ([]domain.ModelInfo, error) {
	return nil, nil
}
func (b *blockingRunner) RefreshAvailableModels(context.Context) ([]domain.ModelInfo, error) {
	return nil, nil
}
func (b *blockingRunner) CancelCurrent() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.running {
		return false
	}
	b.cancelled = true
	close(b.release)
	return true
}
func (b *blockingRunner) IsRunning() bool           { b.mu.Lock(); defer b.mu.Unlock(); return b.running }
func (b *blockingRunner) SetBackend(n string) error { b.backend = n; return nil }
func (b *blockingRunner) GetBackend() string        { return b.backend }

func waitRunning(t *testing.T, r domain.AgentRunner) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if r.IsRunning() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("runner never started")
}

func TestRunnerPoolTopicsRunInParallel(t *testing.T) {
	var made []*blockingRunner
	pool := NewRunnerPool(func() domain.AgentRunner {
		b := newBlockingRunner()
		made = append(made, b)
		return b
	}, 2)

	a, b := pool.ForTopic("1:10"), pool.ForTopic("1:20")
	if a == b {
		t.Fatal("different topics must get different runners")
	}
	if pool.ForTopic("1:10") != a {
		t.Fatal("the same topic must get the same runner")
	}

	go func() { _, _ = a.Execute(context.Background(), domain.PromptOptions{Prompt: "a"}) }()
	waitRunning(t, a)

	done := make(chan string, 1)
	go func() {
		out, _ := b.Execute(context.Background(), domain.PromptOptions{Prompt: "b"})
		done <- out
	}()
	waitRunning(t, b)

	if _, err := a.Execute(context.Background(), domain.PromptOptions{Prompt: "again"}); !errors.Is(err, domain.ErrAgentBusy) {
		t.Errorf("same topic should be busy, got %v", err)
	}
	if !pool.IsRunning() {
		t.Error("pool should report a running turn")
	}

	close(made[1].release)
	if out := <-done; out != "ok:b" {
		t.Errorf("unexpected output %q", out)
	}
	pool.CancelCurrent()
	if !made[0].cancelled {
		t.Error("CancelCurrent on the pool should stop every topic")
	}
}

func TestRunnerPoolCapsConcurrentTurns(t *testing.T) {
	var made []*blockingRunner
	pool := NewRunnerPool(func() domain.AgentRunner {
		b := newBlockingRunner()
		made = append(made, b)
		return b
	}, 1)

	a := pool.ForTopic("a")
	go func() { _, _ = a.Execute(context.Background(), domain.PromptOptions{Prompt: "a"}) }()
	waitRunning(t, a)

	if _, err := pool.ForTopic("b").Execute(context.Background(), domain.PromptOptions{Prompt: "b"}); !errors.Is(err, domain.ErrTooManyTurns) {
		t.Errorf("expected ErrTooManyTurns, got %v", err)
	}
	close(made[0].release)
}

func TestRunnerPoolBackendSwitchReachesAllTopics(t *testing.T) {
	var made []*blockingRunner
	pool := NewRunnerPool(func() domain.AgentRunner {
		b := newBlockingRunner()
		made = append(made, b)
		return b
	}, 0)

	pool.ForTopic("x")
	if err := pool.SetBackend("copilot"); err != nil {
		t.Fatal(err)
	}
	pool.ForTopic("y")
	for i, m := range made {
		if m.backend != "copilot" {
			t.Errorf("runner %d has backend %q", i, m.backend)
		}
	}
	if pool.GetBackend() != "copilot" {
		t.Error("pool should report the new backend")
	}
	if err := pool.SetBackend("nope"); err == nil {
		t.Error("unknown backend should fail")
	}
}
