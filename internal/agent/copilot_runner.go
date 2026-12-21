package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// CopilotRunner implements domain.AgentRunner for GitHub Copilot CLI.
// Copilot CLI does not support streaming JSON — it outputs plain text to stdout.
type CopilotRunner struct {
	binPath    string
	workingDir string
	timeout    time.Duration

	mu         sync.Mutex
	currentCmd *exec.Cmd
	cancelFn   context.CancelFunc
}

// NewCopilotRunner creates a new CopilotRunner instance.
func NewCopilotRunner(binPath, workingDir string, timeout time.Duration) *CopilotRunner {
	return &CopilotRunner{
		binPath:    binPath,
		workingDir: workingDir,
		timeout:    timeout,
	}
}

// Execute runs the Copilot CLI prompt and returns its plain-text output.
// Since Copilot has no streaming, OnTextDelta is called once with the full output.
func (r *CopilotRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return "", domain.ErrEmptyPrompt
	}

	r.mu.Lock()
	if r.currentCmd != nil {
		r.mu.Unlock()
		return "", domain.ErrAgentBusy
	}

	execCtx, cancel := r.buildExecContext(ctx)
	r.cancelFn = cancel

	cmd := exec.CommandContext(execCtx, r.binPath, r.buildArgs(opts)...)
	cmd.Dir = r.resolveWorkingDir(opts.Workspace)
	cmd.Env = filterProxyEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = strings.NewReader("")

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	r.currentCmd = cmd
	r.mu.Unlock()

	defer r.cleanupProcess()

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("failed to start copilot process: %w", err)
	}

	waitErr := cmd.Wait()

	output := strings.TrimSpace(stdoutBuf.String())
	stderrOutput := strings.TrimSpace(stderrBuf.String())

	if waitErr != nil {
		if errors.Is(execCtx.Err(), context.Canceled) {
			return "", domain.ErrExecutionCancelled
		}
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("copilot execution timed out after %v", r.timeout)
		}
		if output == "" && stderrOutput != "" {
			return "", fmt.Errorf("copilot error: %s", stderrOutput)
		}
	}

	if output == "" && stderrOutput != "" {
		output = stderrOutput
	}
	if output == "" {
		output = "(No output returned by Copilot CLI)"
	}

	// Deliver full output via streaming callback (no incremental streaming available)
	if opts.OnTextDelta != nil {
		opts.OnTextDelta(output)
	}

	// Copilot CLI has no persistent conversation IDs; leave conversation tracking empty
	if opts.OnConversation != nil && opts.ConversationID != "" {
		opts.OnConversation(opts.ConversationID)
	}

	return output, nil
}

// GetUsage returns a stub QuotaInfo since Copilot usage is managed by GitHub subscription.
func (r *CopilotRunner) GetUsage(_ context.Context) (*domain.QuotaInfo, error) {
	return &domain.QuotaInfo{
		Description: "GitHub Copilot — usage managed by GitHub subscription",
		Groups: []domain.UsageGroup{
			{
				Name:        "Copilot",
				Description: "No local quota tracking available. Manage usage at github.com/settings/copilot.",
				Buckets:     []domain.UsageBucket{},
			},
		},
	}, nil
}

// GetAvailableModels returns the list of models supported by Copilot CLI.
func (r *CopilotRunner) GetAvailableModels(_ context.Context) ([]domain.ModelInfo, error) {
	return []domain.ModelInfo{
		{ID: "gpt-4o", Name: "GPT-4o"},
		{ID: "claude-3.5-sonnet", Name: "Claude 3.5 Sonnet"},
		{ID: "o1-preview", Name: "o1-preview"},
		{ID: "o1-mini", Name: "o1-mini"},
	}, nil
}

// RefreshAvailableModels returns the latest supported models for Copilot CLI.
func (r *CopilotRunner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return r.GetAvailableModels(ctx)
}

// CancelCurrent terminates the currently running Copilot CLI process group.
func (r *CopilotRunner) CancelCurrent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.currentCmd == nil || r.currentCmd.Process == nil {
		return false
	}

	pgid := r.currentCmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGKILL)

	if r.cancelFn != nil {
		r.cancelFn()
	}

	return true
}

// IsRunning reports whether a Copilot CLI execution is actively running.
func (r *CopilotRunner) IsRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentCmd != nil
}

func (r *CopilotRunner) buildArgs(opts domain.PromptOptions) []string {
	// GitHub Copilot CLI: `copilot suggest -t shell "<prompt>"` or similar.
	// Using `-p` flag for prompt in noninteractive mode.
	return []string{"-p", opts.Prompt, "--no-interactive"}
}

func (r *CopilotRunner) resolveWorkingDir(workspace string) string {
	if workspace != "" {
		return workspace
	}
	return r.workingDir
}

func (r *CopilotRunner) buildExecContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if r.timeout > 0 {
		return context.WithTimeout(ctx, r.timeout)
	}
	return context.WithCancel(ctx)
}

func (r *CopilotRunner) cleanupProcess() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.currentCmd = nil
	r.cancelFn = nil
}

// filterProxyEnv returns a copy of os.Environ() with all proxy variables stripped.
// Copilot CLI must connect directly without inheriting any proxy settings.
func filterProxyEnv() []string {
	var clean []string
	for _, env := range os.Environ() {
		upper := strings.ToUpper(env)
		if strings.HasPrefix(upper, "HTTP_PROXY=") ||
			strings.HasPrefix(upper, "HTTPS_PROXY=") ||
			strings.HasPrefix(upper, "ALL_PROXY=") ||
			strings.HasPrefix(upper, "TELEGRAM_PROXY=") {
			continue
		}
		clean = append(clean, env)
	}
	return clean
}
