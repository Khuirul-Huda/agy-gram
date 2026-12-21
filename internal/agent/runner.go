package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// Runner implements domain.AgentRunner for Antigravity CLI.
type Runner struct {
	binPath    string
	workingDir string
	timeout    time.Duration

	mu         sync.Mutex
	currentCmd *exec.Cmd
	cancelFn   context.CancelFunc

	modelsMu       sync.RWMutex
	cachedModels   []domain.ModelInfo
	modelsExpireAt time.Time

	skipPermissions bool
	guard           domain.CommandChecker
	blockRisky      bool
}

// RunnerOption configures optional Runner behaviour.
type RunnerOption func(*Runner)

// WithSkipPermissions passes --dangerously-skip-permissions to agy. Off by default:
// without it, headless agy approves safe actions itself and refuses the rest.
func WithSkipPermissions(skip bool) RunnerOption {
	return func(r *Runner) { r.skipPermissions = skip }
}

// WithCommandGuard checks every command agy starts. When block is true a risky
// command stops the whole turn; otherwise PromptOptions.OnRiskyCommand is called.
func WithCommandGuard(guard domain.CommandChecker, block bool) RunnerOption {
	return func(r *Runner) {
		r.guard = guard
		r.blockRisky = block
	}
}

// NewRunner creates a new Runner instance.
func NewRunner(binPath, workingDir string, timeout time.Duration, options ...RunnerOption) *Runner {
	r := &Runner{
		binPath:    binPath,
		workingDir: workingDir,
		timeout:    timeout,
		guard:      defaultGuard,
		blockRisky: true,
	}
	for _, opt := range options {
		opt(r)
	}
	return r
}

// Stream JSON structures emitted by agy CLI with --output-format stream-json
type streamEvent struct {
	Event          string        `json:"event"`
	ConversationID string        `json:"conversation_id"`
	Init           *streamInit   `json:"init,omitempty"`
	StepUpdate     *streamStep   `json:"step_update,omitempty"`
	Result         *streamResult `json:"result,omitempty"`
}

type streamInit struct {
	Cwd string `json:"cwd"`
}

type streamStep struct {
	ConversationID string          `json:"conversation_id"`
	StepIndex      int             `json:"step_index"`
	State          string          `json:"state"`
	StepType       string          `json:"step_type"`
	ToolName       string          `json:"tool_name"`
	ToolInfo       *streamToolInfo `json:"tool_info,omitempty"`
	TextDelta      string          `json:"text_delta,omitempty"`
}

type streamToolInfo struct {
	Name       string                 `json:"name"`
	Parameters map[string]interface{} `json:"parameters"`
	Output     string                 `json:"output"`
}

type streamResult struct {
	ConversationID string          `json:"conversation_id"`
	Status         string          `json:"status"`
	Response       string          `json:"response"`
	FinishedReason string          `json:"finished_reason,omitempty"`
	DeniedActions  json.RawMessage `json:"denied_actions,omitempty"`
}

// Execute runs the agy prompt command with real-time stream parsing.
func (r *Runner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return "", domain.ErrEmptyPrompt
	}

	// Ensure only one execution runs at a time to prevent server overload
	r.mu.Lock()
	if r.currentCmd != nil {
		r.mu.Unlock()
		return "", domain.ErrAgentBusy
	}

	var execCtx context.Context
	var cancel context.CancelFunc
	if r.timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, r.timeout)
	} else {
		execCtx, cancel = context.WithCancel(ctx)
	}
	r.cancelFn = cancel

	args := r.buildArgs(opts)
	cmd := exec.CommandContext(execCtx, r.binPath, args...)
	if opts.Workspace != "" {
		cmd.Dir = opts.Workspace
	} else {
		cmd.Dir = r.workingDir
	}

	// Ensure agy CLI process NEVER inherits any proxy; it must run 100% direct without proxy
	var cleanEnv []string
	for _, env := range os.Environ() {
		upper := strings.ToUpper(env)
		if strings.HasPrefix(upper, "HTTP_PROXY=") ||
			strings.HasPrefix(upper, "HTTPS_PROXY=") ||
			strings.HasPrefix(upper, "ALL_PROXY=") ||
			strings.HasPrefix(upper, "TELEGRAM_PROXY=") {
			continue
		}
		cleanEnv = append(cleanEnv, env)
	}
	cmd.Env = cleanEnv

	// Put process into its own process group to ensure clean termination of children,
	// and on timeout or cancel kill the whole group, not only agy itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = strings.NewReader("")

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		r.mu.Unlock()
		return "", fmt.Errorf("failed to create stdout pipe: %w", err)
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	r.currentCmd = cmd
	r.mu.Unlock()

	defer r.cleanupProcess()

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("failed to start agent process: %w", err)
	}

	var (
		convMu            sync.Mutex
		conversationID    string
		finalResponse     string
		textDeltas        strings.Builder
		rawStdout         strings.Builder
		seenToolSteps     = make(map[int]bool)
		seenThinkingSteps = make(map[int]bool)
		thinkingMu        sync.Mutex
		blocked           *domain.BlockedCommandError
		deniedActions     []string
	)

	getConvID := func() string {
		convMu.Lock()
		defer convMu.Unlock()
		if conversationID != "" {
			return conversationID
		}
		return opts.ConversationID
	}

	setConvID := func(cid string) {
		convMu.Lock()
		defer convMu.Unlock()
		if cid != "" && conversationID == "" {
			conversationID = cid
			if opts.OnConversation != nil {
				opts.OnConversation(cid)
			}
		}
	}

	// 1. Background real-time thinking poller: streams thinking immediately as it is written to transcript
	stopThinking := make(chan struct{})
	var thinkingWg sync.WaitGroup
	if opts.VerboseThinking && opts.OnThinking != nil {
		thinkingWg.Add(1)
		go func() {
			defer thinkingWg.Done()
			ticker := time.NewTicker(350 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					cid := getConvID()
					if cid != "" {
						thoughts := pollNewThinking(cid, seenThinkingSteps, &thinkingMu)
						for _, th := range thoughts {
							opts.OnThinking(th)
						}
					}
				case <-stopThinking:
					return
				}
			}
		}()
	}

	// 2. Stream read stdout using bufio.Reader without arbitrary line length limits (prevents stuck pipe deadlocks)
	reader := bufio.NewReaderSize(stdoutPipe, 64*1024)

readLoop:
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			rawStdout.WriteString(line)
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "{") {
				var ev streamEvent
				if err := json.Unmarshal([]byte(trimmed), &ev); err == nil {
					if ev.ConversationID != "" {
						setConvID(ev.ConversationID)
					}

					if ev.StepUpdate != nil {
						step := ev.StepUpdate
						if step.ConversationID != "" {
							setConvID(step.ConversationID)
						}

						// Tool executions (run_command, edit_file, write_file, read_file, ask_question)
						if step.StepType == "tool" && step.State == "ACTIVE" {
							if !seenToolSteps[step.StepIndex] {
								seenToolSteps[step.StepIndex] = true
								if cmdStr := handleToolStep(step, getConvID(), opts); cmdStr != "" {
									if b := r.checkCommand(cmdStr, opts); b != nil {
										blocked = b
										r.killProcessGroup(cmd)
										break readLoop
									}
								}
							}
						}

						// Accumulate response text deltas
						if step.StepType == "agent_response" && step.TextDelta != "" {
							textDeltas.WriteString(step.TextDelta)
							if opts.OnTextDelta != nil {
								opts.OnTextDelta(step.TextDelta)
							}
						}
					}

					if ev.Result != nil {
						if ev.Result.ConversationID != "" {
							setConvID(ev.Result.ConversationID)
						}
						if ev.Result.Response != "" {
							finalResponse = ev.Result.Response
						}
						deniedActions = append(deniedActions, parseDeniedActions(ev.Result.DeniedActions)...)
					}
				}
			}
		}

		if readErr != nil {
			break
		}
	}

	// Stop real-time thinking background poller and run final sweep
	close(stopThinking)
	thinkingWg.Wait()

	if opts.VerboseThinking && opts.OnThinking != nil {
		cid := getConvID()
		if cid != "" {
			for _, th := range pollNewThinking(cid, seenThinkingSteps, &thinkingMu) {
				opts.OnThinking(th)
			}
		}
	}

	waitErr := cmd.Wait()
	stderrOutput := stderrBuf.String()

	if blocked != nil {
		return "", blocked
	}
	if len(deniedActions) > 0 && opts.OnDeniedActions != nil {
		opts.OnDeniedActions(deniedActions)
	}

	if waitErr != nil {
		if errors.Is(execCtx.Err(), context.Canceled) {
			return "", domain.ErrExecutionCancelled
		}
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("agent execution timed out after %v", r.timeout)
		}
		if finalResponse == "" && textDeltas.Len() == 0 && stderrOutput != "" {
			return "", fmt.Errorf("agent error: %s", strings.TrimSpace(stderrOutput))
		}
	}

	// Determine best output text
	output := finalResponse
	if strings.TrimSpace(output) == "" {
		output = textDeltas.String()
	}
	if strings.TrimSpace(output) == "" {
		output = rawStdout.String()
	}
	if strings.TrimSpace(output) == "" && stderrOutput != "" {
		output = strings.TrimSpace(stderrOutput)
	}
	if strings.TrimSpace(output) == "" {
		output = "(No output returned by agent)"
	}

	return strings.TrimSpace(output), nil
}

// CancelCurrent terminates the currently running agent process group.
func (r *Runner) CancelCurrent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.currentCmd == nil || r.currentCmd.Process == nil {
		return false
	}

	// Kill entire process group by sending negative PID
	pgid := r.currentCmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGKILL)

	if r.cancelFn != nil {
		r.cancelFn()
	}

	return true
}

// IsRunning reports whether an agent execution is actively running.
func (r *Runner) IsRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentCmd != nil
}

// checkCommand runs the guard on a command agy just started. It returns an error
// when the turn must stop, and calls OnRiskyCommand when the guard only warns.
func (r *Runner) checkCommand(cmdStr string, opts domain.PromptOptions) *domain.BlockedCommandError {
	if r.guard == nil {
		return nil
	}
	risky, reason := r.guard.Check(cmdStr)
	if !risky {
		return nil
	}
	if r.blockRisky {
		return &domain.BlockedCommandError{Command: cmdStr, Reason: reason}
	}
	if opts.OnRiskyCommand != nil {
		opts.OnRiskyCommand(cmdStr, reason)
	}
	return nil
}

// killProcessGroup stops agy and every child it started, such as the shell running a command.
func (r *Runner) killProcessGroup(cmd *exec.Cmd) {
	_ = killGroup(cmd)
}

// killGroup sends SIGKILL to the process group led by cmd.
func killGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// parseDeniedActions accepts the denied_actions field in either of the shapes it may
// take (a list of strings or a list of objects) and returns one line per action.
func parseDeniedActions(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var asStrings []string
	if err := json.Unmarshal(raw, &asStrings); err == nil {
		return asStrings
	}
	var asObjects []map[string]interface{}
	if err := json.Unmarshal(raw, &asObjects); err != nil {
		return []string{strings.TrimSpace(string(raw))}
	}
	var out []string
	for _, obj := range asObjects {
		var parts []string
		for _, key := range []string{"tool", "tool_name", "name", "action", "command", "target", "path", "reason", "rule"} {
			if v, ok := obj[key]; ok && v != nil {
				if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
					parts = append(parts, s)
				}
			}
		}
		if len(parts) == 0 {
			b, _ := json.Marshal(obj)
			parts = append(parts, string(b))
		}
		out = append(out, strings.Join(parts, " · "))
	}
	return out
}

func (r *Runner) buildArgs(opts domain.PromptOptions) []string {
	args := []string{"-p", opts.Prompt, "--output-format", "stream-json"}
	if r.skipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}

	// Resume only by the stored conversation id. "-c" would pick the newest
	// conversation in the folder, which can belong to another topic.
	if opts.ConversationID != "" {
		args = append(args, "--conversation", opts.ConversationID)
	}
	if opts.Mode != "" {
		args = append(args, "--mode", opts.Mode)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Effort != "" {
		args = append(args, "--effort", opts.Effort)
	}

	return args
}

func (r *Runner) cleanupProcess() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.currentCmd = nil
	r.cancelFn = nil
}

// GetUsage executes /usage command against agy CLI with json output and parses quota information.
func (r *Runner) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	// agy -p "/usage" --output-format json
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, r.binPath, "-p", "/usage", "--output-format", "json")
	cmd.Dir = r.workingDir

	var cleanEnv []string
	for _, env := range os.Environ() {
		upper := strings.ToUpper(env)
		if strings.HasPrefix(upper, "HTTP_PROXY=") ||
			strings.HasPrefix(upper, "HTTPS_PROXY=") ||
			strings.HasPrefix(upper, "ALL_PROXY=") ||
			strings.HasPrefix(upper, "TELEGRAM_PROXY=") {
			continue
		}
		cleanEnv = append(cleanEnv, env)
	}
	cmd.Env = cleanEnv

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to run agy /usage: %w", err)
	}

	var raw struct {
		Status  string `json:"status"`
		Command *struct {
			Name string `json:"name"`
			Data *struct {
				Description string `json:"description"`
				Groups      []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						ID                string  `json:"id"`
						Name              string  `json:"name"`
						Description       string  `json:"description"`
						Window            string  `json:"window"`
						RemainingFraction float64 `json:"remaining_fraction"`
						ResetTime         string  `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}

	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse /usage json output: %w", err)
	}

	if raw.Command == nil || raw.Command.Data == nil {
		return nil, errors.New("usage command data not found in agy output")
	}

	info := &domain.QuotaInfo{
		Description: raw.Command.Data.Description,
	}

	for _, g := range raw.Command.Data.Groups {
		group := domain.UsageGroup{
			Name:        g.Name,
			Description: g.Description,
		}
		for _, b := range g.Buckets {
			var resetT time.Time
			if b.ResetTime != "" {
				resetT, _ = time.Parse(time.RFC3339, b.ResetTime)
			}
			group.Buckets = append(group.Buckets, domain.UsageBucket{
				ID:                b.ID,
				Name:              b.Name,
				Description:       b.Description,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				ResetTime:         resetT,
			})
		}
		info.Groups = append(info.Groups, group)
	}

	return info, nil
}

// pollNewThinking parses new thinking blocks from transcript that haven't been emitted yet.
func pollNewThinking(convID string, seenSteps map[int]bool, mu *sync.Mutex) []string {
	if convID == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}

	baseDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	transcriptPath := filepath.Join(baseDir, "transcript.jsonl")

	f, err := os.Open(transcriptPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	var newThoughts []string
	reader := bufio.NewReaderSize(f, 64*1024)

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var step struct {
				StepIndex int    `json:"step_index"`
				Type      string `json:"type"`
				Thinking  string `json:"thinking"`
			}
			if err := json.Unmarshal(line, &step); err == nil {
				if step.Type == "PLANNER_RESPONSE" {
					if mu != nil {
						mu.Lock()
					}
					isSeen := seenSteps[step.StepIndex]
					if !isSeen {
						seenSteps[step.StepIndex] = true
					}
					if mu != nil {
						mu.Unlock()
					}
					if !isSeen {
						if th := strings.TrimSpace(step.Thinking); th != "" {
							newThoughts = append(newThoughts, th)
						}
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}

	return newThoughts
}

func truncateSnippet(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "\n...(dipotong karena panjang)"
}

// fetchToolCallDetails retrieves tool parameters from the conversation logs.
// It prioritizes transcript_full.jsonl which contains untruncated content, with fallback to transcript.jsonl.
func fetchToolCallDetails(convID string, stepIndex int, toolName string) map[string]interface{} {
	if convID == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}

	baseDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	logPaths := []string{
		filepath.Join(baseDir, "transcript_full.jsonl"),
		filepath.Join(baseDir, "transcript.jsonl"),
	}

	for _, p := range logPaths {
		if args := readToolCallFromLog(p, stepIndex, toolName); len(args) > 0 {
			return args
		}
	}

	// Brief pause if log write is still buffering
	time.Sleep(60 * time.Millisecond)
	for _, p := range logPaths {
		if args := readToolCallFromLog(p, stepIndex, toolName); len(args) > 0 {
			return args
		}
	}

	return nil
}

func readToolCallFromLog(filePath string, targetStep int, toolName string) map[string]interface{} {
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 4*1024*1024)

	var latestMatch map[string]interface{}

	for scanner.Scan() {
		line := scanner.Bytes()
		var entry struct {
			StepIndex int    `json:"step_index"`
			Type      string `json:"type"`
			ToolCalls []struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}

		isNearStep := entry.StepIndex == targetStep || entry.StepIndex == targetStep-1 || entry.StepIndex == targetStep+1
		for _, tc := range entry.ToolCalls {
			if tc.Name == toolName {
				if isNearStep {
					return tc.Args
				}
				latestMatch = tc.Args
			}
		}
	}

	return latestMatch
}

func getToolArgString(args map[string]interface{}, key string) string {
	if args == nil {
		return ""
	}
	val, ok := args[key]
	if !ok || val == nil {
		return ""
	}
	if s, ok := val.(string); ok {
		return unescapeTranscriptArg(s)
	}
	return fmt.Sprintf("%v", val)
}

func formatDiff(targetContent, replacementContent string) string {
	var sb strings.Builder
	if targetContent != "" {
		sb.WriteString("--- Sebelum\n")
		lines := strings.Split(targetContent, "\n")
		if len(lines) > 20 {
			for _, l := range lines[:10] {
				sb.WriteString("- " + l + "\n")
			}
			sb.WriteString("- ... (dipotong)\n")
			for _, l := range lines[len(lines)-10:] {
				sb.WriteString("- " + l + "\n")
			}
		} else {
			for _, l := range lines {
				sb.WriteString("- " + l + "\n")
			}
		}
	}
	if replacementContent != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("+++ Sesudah\n")
		lines := strings.Split(replacementContent, "\n")
		if len(lines) > 20 {
			for _, l := range lines[:10] {
				sb.WriteString("+ " + l + "\n")
			}
			sb.WriteString("+ ... (dipotong)\n")
			for _, l := range lines[len(lines)-10:] {
				sb.WriteString("+ " + l + "\n")
			}
		} else {
			for _, l := range lines {
				sb.WriteString("+ " + l + "\n")
			}
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func formatWriteContent(codeContent string) string {
	var sb strings.Builder
	sb.WriteString("+++ File Baru\n")
	lines := strings.Split(codeContent, "\n")
	if len(lines) > 25 {
		for _, l := range lines[:15] {
			sb.WriteString("+ " + l + "\n")
		}
		sb.WriteString("+ ... (dipotong)\n")
		for _, l := range lines[len(lines)-10:] {
			sb.WriteString("+ " + l + "\n")
		}
	} else {
		for _, l := range lines {
			sb.WriteString("+ " + l + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// unescapeTranscriptArg unescapes JSON string quoting used in transcript logs.
func unescapeTranscriptArg(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "\"") && strings.HasSuffix(raw, "\"") {
		var decoded string
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			return decoded
		}
	}
	return raw
}
