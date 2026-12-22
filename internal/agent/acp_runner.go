package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// ACPAgent describes how to start an agent that speaks the Agent Client Protocol.
type ACPAgent struct {
	Name    string   // short id, e.g. "agy", "claude", "opencode"
	Title   string   // display name
	Command string   // binary
	Args    []string // e.g. ["acp"]
	Env     []string // extra KEY=VALUE pairs
	// StripProxy removes HTTP(S)_PROXY and ALL_PROXY from the agent's environment.
	StripProxy bool
}

// ACPProcess is one running agent process shared by every topic that uses the
// agent. It is started on first use and restarted if it exits.
type ACPProcess struct {
	agent ACPAgent
	dir   string

	mu   sync.Mutex
	conn *acp.Conn

	modelsMu sync.Mutex
	models   []domain.ModelInfo
}

// NewACPProcess prepares (but does not start) an agent process.
func NewACPProcess(agent ACPAgent, dir string) *ACPProcess {
	return &ACPProcess{agent: agent, dir: dir}
}

// Agent returns the agent description.
func (p *ACPProcess) Agent() ACPAgent { return p.agent }

// Conn returns a live connection, starting the agent when needed.
func (p *ACPProcess) Conn(ctx context.Context) (*acp.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil && p.conn.Alive() {
		return p.conn, nil
	}
	if p.conn != nil {
		slog.Warn("ACP agent exited, starting it again", "agent", p.agent.Name, "stderr", lastLine(p.conn.Stderr()))
	}
	conn, err := acp.Start(ctx, acp.Options{
		Command:    p.agent.Command,
		Args:       p.agent.Args,
		Env:        agentEnv(p.agent),
		Dir:        p.dir,
		ClientName: "agent-gram",
	})
	if err != nil {
		return nil, err
	}
	p.conn = conn
	return conn, nil
}

// Close stops the agent process.
func (p *ACPProcess) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn = nil
	}
}

func agentEnv(a ACPAgent) []string {
	return append(childEnv(a.StripProxy), a.Env...)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ACPRunner runs turns for one topic against an ACP agent. It implements domain.AgentRunner.
type ACPRunner struct {
	proc              *ACPProcess
	workingDir        string
	timeout           time.Duration
	permissionTimeout time.Duration
	guard             domain.CommandChecker
	blockRisky        bool
	fallback          domain.AgentRunner // answers usage questions when set (agy print runner)
	modeAliases       map[string]string  // bridge mode name -> agent mode id
	bridgeApprove     map[string]bool    // bridge modes in which the bridge answers safe permission requests

	mu      sync.Mutex
	conn    *acp.Conn
	setup   *acp.SessionSetup
	cwd     string
	mode    string // bridge mode last applied
	modeID  string // the agent's mode id it was applied as
	model   string
	effort  string
	running bool
	cancel  context.CancelFunc
}

// ACPRunnerOption configures an ACPRunner.
type ACPRunnerOption func(*ACPRunner)

// WithACPGuard checks commands the agent runs without asking. With block, a risky
// one ends the turn; otherwise OnRiskyCommand is called.
func WithACPGuard(guard domain.CommandChecker, block bool) ACPRunnerOption {
	return func(r *ACPRunner) { r.guard, r.blockRisky = guard, block }
}

// WithPermissionTimeout sets how long a permission prompt waits before it denies.
func WithPermissionTimeout(d time.Duration) ACPRunnerOption {
	return func(r *ACPRunner) { r.permissionTimeout = d }
}

// WithFallback answers GetUsage (and models, when the agent lists none) from another runner.
func WithFallback(f domain.AgentRunner) ACPRunnerOption {
	return func(r *ACPRunner) { r.fallback = f }
}

// WithModeAliases maps bridge mode names (auto, accept-edits, plan) to the agent's mode ids.
func WithModeAliases(aliases map[string]string) ACPRunnerOption {
	return func(r *ACPRunner) { r.modeAliases = aliases }
}

// WithBridgeApproval makes the bridge answer the agent's permission requests
// itself in the given bridge modes: requests the guard finds safe are allowed
// once without asking, risky ones still go to the user. Paired with an agent
// mode that asks before every command, this is how "auto" keeps the guard in
// front of commands instead of noticing them after they started.
func WithBridgeApproval(modes ...string) ACPRunnerOption {
	return func(r *ACPRunner) {
		r.bridgeApprove = map[string]bool{}
		for _, m := range modes {
			r.bridgeApprove[m] = true
		}
	}
}

// NewACPRunner creates a runner for one topic on a shared agent process.
func NewACPRunner(proc *ACPProcess, workingDir string, timeout time.Duration, options ...ACPRunnerOption) *ACPRunner {
	r := &ACPRunner{
		proc:              proc,
		workingDir:        workingDir,
		timeout:           timeout,
		permissionTimeout: 5 * time.Minute,
		guard:             defaultGuard,
		blockRisky:        true,
	}
	for _, o := range options {
		o(r)
	}
	return r
}

// Execute sends one prompt as a turn and streams what the agent does into opts' callbacks.
func (r *ACPRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return "", domain.ErrEmptyPrompt
	}

	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return "", domain.ErrAgentBusy
	}
	var turnCtx context.Context
	var cancel context.CancelFunc
	if r.timeout > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, r.timeout)
	} else {
		turnCtx, cancel = context.WithCancel(ctx)
	}
	r.running = true
	r.cancel = cancel
	r.mu.Unlock()

	defer func() {
		cancel()
		r.mu.Lock()
		r.running = false
		r.cancel = nil
		r.mu.Unlock()
	}()

	conn, err := r.proc.Conn(turnCtx)
	if err != nil {
		return "", fmt.Errorf("could not start %s: %w", r.proc.agent.Title, err)
	}

	turn := newACPTurn(turnCtx, r, opts, cancel)
	setup, err := r.ensureSession(turnCtx, conn, opts, turn)
	if err != nil {
		return "", r.explain("session", err)
	}
	r.applySettings(turnCtx, conn, setup, opts)

	type promptResult struct {
		res *acp.PromptResult
		err error
	}
	// The prompt call outlives turnCtx so a cancelled turn can still end
	// cleanly; promptCancel stops waiting for it once Execute returns.
	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	done := make(chan promptResult, 1)
	go func() {
		res, err := conn.Prompt(promptCtx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: opts.Prompt}})
		done <- promptResult{res, err}
	}()

	var result promptResult
	select {
	case result = <-done:
	case <-turnCtx.Done():
		// Ask the agent to stop, then give it a moment to wrap up the turn.
		_ = conn.Cancel(setup.SessionID)
		select {
		case result = <-done:
		case <-time.After(cancelGrace):
			result = promptResult{err: turnCtx.Err()}
		}
	}

	if blocked := turn.blockedErr(); blocked != nil {
		// session/cancel asks the agent to stop, but the command runs in the
		// agent's own process tree. If it is still running, stop the agent
		// (it starts again on the next turn).
		if !turn.waitToolEnd(turn.blockedToolID(), blockStopWait) {
			slog.Warn("Blocked command still running after cancel, stopping the agent",
				"agent", r.proc.agent.Name, "command", blocked.Command)
			r.proc.Close()
		}
		return "", blocked
	}
	if errors.Is(turnCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return "", fmt.Errorf("agent execution timed out after %v", r.timeout)
	}
	if result.err != nil {
		if turnCtx.Err() != nil {
			return "", domain.ErrExecutionCancelled
		}
		return "", r.explain("", result.err)
	}

	switch result.res.StopReason {
	case "cancelled":
		return "", domain.ErrExecutionCancelled
	case "refusal":
		return "", fmt.Errorf("%s refused to continue this turn", r.proc.agent.Title)
	}

	output := strings.TrimSpace(turn.text())
	switch result.res.StopReason {
	case "max_tokens":
		output += "\n\n(reply cut off: the agent hit its token limit)"
	case "max_turn_requests":
		output += "\n\n(turn stopped: the agent hit its step limit)"
	}
	if output == "" {
		output = "(No output returned by agent)"
	}
	return output, nil
}

// explain names the agent in an error and turns "authentication required" into
// something the user can act on.
func (r *ACPRunner) explain(what string, err error) error {
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == acp.CodeAuthRequired {
		return fmt.Errorf("%s is not signed in on the server: run it once in a shell as the bot's user and log in, or set its API key (%w)", r.proc.agent.Title, err)
	}
	if what != "" {
		return fmt.Errorf("%s %s: %w", r.proc.agent.Title, what, err)
	}
	return fmt.Errorf("%s: %w", r.proc.agent.Title, err)
}

// ensureSession reuses the topic's session, reopens a stored one, or creates a new one.
func (r *ACPRunner) ensureSession(ctx context.Context, conn *acp.Conn, opts domain.PromptOptions, turn *acpTurn) (*acp.SessionSetup, error) {
	cwd := opts.Workspace
	if cwd == "" {
		cwd = r.workingDir
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	r.mu.Lock()
	reuse := r.setup != nil && r.conn == conn && r.cwd == cwd && opts.ConversationID == r.setup.SessionID
	current := r.setup
	r.mu.Unlock()

	if reuse {
		conn.Register(current.SessionID, turn)
		return current, nil
	}

	var setup *acp.SessionSetup
	var err error
	if opts.ConversationID != "" {
		setup, err = conn.OpenSession(ctx, opts.ConversationID, cwd, turn)
		if err != nil {
			slog.Info("Could not reopen agent session, starting a new one", "agent", r.proc.agent.Name, "session", opts.ConversationID, "error", err)
		}
	}
	if setup == nil {
		setup, err = conn.NewSession(ctx, cwd, turn)
		if err != nil {
			return nil, err
		}
	}

	r.mu.Lock()
	r.conn, r.setup, r.cwd = conn, setup, cwd
	r.mode, r.modeID, r.model, r.effort = "", "", "", ""
	r.mu.Unlock()

	r.proc.rememberModels(setup)
	if setup.SessionID != opts.ConversationID && opts.OnConversation != nil {
		opts.OnConversation(setup.SessionID)
	}
	return setup, nil
}

// applySettings pushes the topic's mode, model and effort to the session when they changed.
func (r *ACPRunner) applySettings(ctx context.Context, conn *acp.Conn, setup *acp.SessionSetup, opts domain.PromptOptions) {
	r.mu.Lock()
	mode, model, effort := r.mode, r.model, r.effort
	r.mu.Unlock()

	if opts.Mode != "" && opts.Mode != mode {
		want := opts.Mode
		if alias, ok := r.modeAliases[want]; ok {
			want = alias
		}
		if id, ok := setup.MatchMode(want); ok {
			if err := conn.SetMode(ctx, setup, id); err != nil {
				slog.Warn("Agent refused mode change", "agent", r.proc.agent.Name, "mode", id, "error", err)
			} else {
				r.mu.Lock()
				r.modeID = id
				r.mu.Unlock()
			}
		} else {
			slog.Info("Agent has no matching mode, keeping its default", "agent", r.proc.agent.Name, "mode", opts.Mode, "offered", setup.ModeIDs())
		}
		mode = opts.Mode
	}
	if opts.Model != "" && opts.Model != model {
		if err := conn.SetModel(ctx, setup, opts.Model); err != nil {
			slog.Warn("Agent refused model change", "agent", r.proc.agent.Name, "model", opts.Model, "error", err)
		}
		model = opts.Model
	}
	if opts.Effort != "" && opts.Effort != effort {
		if setup.ConfigOption("thought_level") != nil {
			if err := conn.SetEffort(ctx, setup, opts.Effort); err != nil {
				slog.Warn("Agent refused effort change", "agent", r.proc.agent.Name, "effort", opts.Effort, "error", err)
			}
		}
		effort = opts.Effort
	}

	r.mu.Lock()
	r.mode, r.model, r.effort = mode, model, effort
	r.mu.Unlock()
}

// CancelCurrent stops the running turn (session/cancel, then gives up waiting).
func (r *ACPRunner) CancelCurrent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running || r.cancel == nil {
		return false
	}
	r.cancel()
	return true
}

// IsRunning reports whether a turn is running.
func (r *ACPRunner) IsRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// GetUsage asks the fallback runner; ACP has no standard usage call.
func (r *ACPRunner) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	if r.fallback != nil {
		return r.fallback.GetUsage(ctx)
	}
	return nil, fmt.Errorf("%s does not report usage", r.proc.agent.Title)
}

// GetAvailableModels returns the models the agent's sessions advertise.
func (r *ACPRunner) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	if models := r.proc.cachedModels(); len(models) > 0 {
		return models, nil
	}
	return r.RefreshAvailableModels(ctx)
}

// RefreshAvailableModels opens a throwaway session to read the model list.
func (r *ACPRunner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	conn, err := r.proc.Conn(ctx)
	if err == nil {
		var setup *acp.SessionSetup
		setup, err = conn.NewSession(ctx, r.workingDir, nopHandler{})
		if err == nil {
			conn.Unregister(setup.SessionID)
			r.proc.rememberModels(setup)
			if models := r.proc.cachedModels(); len(models) > 0 {
				return models, nil
			}
		}
	}
	if r.fallback != nil {
		return r.fallback.GetAvailableModels(ctx)
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s lists no models", r.proc.agent.Title)
}

func (p *ACPProcess) rememberModels(setup *acp.SessionSetup) {
	var models []domain.ModelInfo
	for _, m := range setup.Models() {
		name := m.Name
		if name == "" {
			name = m.ModelID
		}
		models = append(models, domain.ModelInfo{ID: m.ModelID, Name: name})
	}
	if len(models) == 0 {
		return
	}
	p.modelsMu.Lock()
	p.models = models
	p.modelsMu.Unlock()
}

func (p *ACPProcess) cachedModels() []domain.ModelInfo {
	p.modelsMu.Lock()
	defer p.modelsMu.Unlock()
	return append([]domain.ModelInfo(nil), p.models...)
}

type nopHandler struct{}

func (nopHandler) OnUpdate(acp.SessionUpdate) {}
func (nopHandler) OnPermission(context.Context, acp.PermissionRequest) acp.PermissionOutcome {
	return acp.PermissionOutcome{Cancelled: true}
}

// acpTurn receives the agent's updates for one turn and maps them onto PromptOptions callbacks.
type acpTurn struct {
	r      *ACPRunner
	opts   domain.PromptOptions
	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	out       strings.Builder
	thoughtID string
	thought   strings.Builder
	tools     map[string]*acp.ToolCall
	emitted   map[string]bool
	approved  map[string]bool // tool calls the user already decided on
	asked     map[string]bool // tool calls (and commands) a permission request was made for
	warned    map[string]bool
	blocked   *domain.BlockedCommandError
	blockedID string
}

func newACPTurn(ctx context.Context, r *ACPRunner, opts domain.PromptOptions, cancel context.CancelFunc) *acpTurn {
	return &acpTurn{
		r: r, opts: opts, ctx: ctx, cancel: cancel,
		tools:    map[string]*acp.ToolCall{},
		emitted:  map[string]bool{},
		approved: map[string]bool{},
		asked:    map[string]bool{},
		warned:   map[string]bool{},
	}
}

func (t *acpTurn) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.String()
}

// cancelGrace is how long a cancelled turn waits for the agent to end it.
var cancelGrace = 10 * time.Second

// blockStopWait is how long a blocked command may take to end after session/cancel.
var blockStopWait = 3 * time.Second

func (t *acpTurn) blockedToolID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.blockedID
}

// waitToolEnd waits until a tool call is reported completed or failed.
func (t *acpTurn) waitToolEnd(id string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		t.mu.Lock()
		tc := t.tools[id]
		ended := tc == nil || tc.Status == "completed" || tc.Status == "failed"
		t.mu.Unlock()
		if ended || time.Now().After(deadline) {
			return ended
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (t *acpTurn) blockedErr() *domain.BlockedCommandError {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.blocked
}

// OnUpdate implements acp.Handler.
func (t *acpTurn) OnUpdate(u acp.SessionUpdate) {
	switch u.SessionUpdate {
	case "agent_message_chunk":
		chunk := u.ChunkText()
		if chunk == "" {
			return
		}
		t.mu.Lock()
		t.out.WriteString(chunk)
		t.mu.Unlock()
		if t.opts.OnTextDelta != nil {
			t.opts.OnTextDelta(chunk)
		}

	case "agent_thought_chunk":
		chunk := u.ChunkText()
		if chunk == "" || !t.opts.VerboseThinking || t.opts.OnThinking == nil {
			return
		}
		t.mu.Lock()
		if u.MessageID != "" && u.MessageID != t.thoughtID {
			t.thoughtID = u.MessageID
			t.thought.Reset()
		}
		t.thought.WriteString(chunk)
		full := t.thought.String()
		t.mu.Unlock()
		t.opts.OnThinking(full)

	case "tool_call", "tool_call_update":
		t.onTool(u)

	case "current_mode_update":
		// The agent changed its own mode (Claude Code leaves plan mode when the
		// user accepts a plan). The topic's mode is applied again next turn.
		t.r.mu.Lock()
		if u.CurrentModeID != t.r.modeID {
			t.r.mode, t.r.modeID = "", ""
		}
		t.r.mu.Unlock()
	}
}

func (t *acpTurn) onTool(u acp.SessionUpdate) {
	t.mu.Lock()
	tc := t.tools[u.ToolCallID]
	if tc == nil {
		tc = &acp.ToolCall{ToolCallID: u.ToolCallID}
		t.tools[u.ToolCallID] = tc
	}
	if u.Title != "" {
		tc.Title = u.Title
	}
	if u.Kind != "" {
		tc.Kind = u.Kind
	}
	if u.Status != "" {
		tc.Status = u.Status
	}
	if len(u.RawInput) > 0 {
		tc.RawInput = u.RawInput
	}
	if len(u.Locations) > 0 {
		tc.Locations = u.Locations
	}
	if content := u.ToolContent(); len(content) > 0 {
		tc.Content = content
	}
	snapshot := *tc
	approved := t.approved[tc.ToolCallID]
	t.mu.Unlock()

	running := snapshot.Status == "in_progress" || snapshot.Status == "completed"
	if snapshot.Kind == "execute" && running && !approved && t.ctx.Err() == nil {
		if cmd := toolCommand(snapshot); cmd != "" && t.r.guard != nil {
			if risky, reason := t.r.guard.Check(cmd); risky {
				t.onRiskyRun(snapshot.ToolCallID, cmd, reason)
			}
		}
	}

	t.maybeEmit(snapshot)
}

// riskyGrace is how long a risky command marked as running may wait for its
// permission request: some agents (Codex) report the call as in_progress
// first and ask right after.
var riskyGrace = 1500 * time.Millisecond

// onRiskyRun handles a risky command the agent seems to run without asking.
func (t *acpTurn) onRiskyRun(id, cmd, reason string) {
	t.mu.Lock()
	if t.warned[id] {
		t.mu.Unlock()
		return
	}
	t.warned[id] = true
	t.mu.Unlock()

	time.AfterFunc(riskyGrace, func() {
		t.mu.Lock()
		if t.decidedLocked(id, cmd) || t.ctx.Err() != nil {
			t.mu.Unlock()
			return
		}
		if !t.r.blockRisky {
			t.mu.Unlock()
			if t.opts.OnRiskyCommand != nil {
				t.opts.OnRiskyCommand(cmd, reason)
			}
			return
		}
		if t.blocked == nil {
			t.blocked = &domain.BlockedCommandError{Command: cmd, Reason: reason}
			t.blockedID = id
		}
		t.mu.Unlock()
		t.cancel() // Execute sends session/cancel and returns the block
	})
}

// decidedLocked reports whether the user was asked about this tool call (by id,
// or by command when an agent uses another id in its request). Callers hold t.mu.
func (t *acpTurn) decidedLocked(id, cmd string) bool {
	return t.approved[id] || t.asked[id] || (cmd != "" && t.asked["cmd:"+cmd])
}

// maybeEmit reports a tool call to the live card once it has enough detail.
func (t *acpTurn) maybeEmit(tc acp.ToolCall) {
	if t.opts.OnToolEvent == nil && t.opts.OnCommand == nil {
		return
	}
	var ev domain.ToolEvent
	switch tc.Kind {
	case "execute":
		cmd := inputCommand(tc)
		if cmd == "" {
			// Some agents send the command only in a later update; the title
			// ("Terminal", or the command itself) is used once the call ends.
			if tc.Status != "completed" && tc.Status != "failed" {
				return
			}
			cmd = toolCommand(tc)
		}
		if cmd == "" {
			return
		}
		ev = domain.ToolEvent{Kind: domain.ToolKindCommand, ToolName: "run_command", Target: cmd}
	case "edit", "delete", "move":
		path, diff := toolDiff(tc)
		if diff == "" && tc.Status != "completed" && tc.Status != "failed" {
			return // wait for the diff
		}
		if path == "" {
			path = tc.Title
		}
		ev = domain.ToolEvent{Kind: domain.ToolKindEdit, ToolName: tc.Kind, Target: path, Detail: diff}
	case "read":
		path := ""
		if len(tc.Locations) > 0 {
			path = tc.Locations[0].Path
		}
		if path == "" {
			path = tc.Title
		}
		ev = domain.ToolEvent{Kind: domain.ToolKindRead, ToolName: "read_file", Target: path}
	default:
		if tc.Title == "" {
			return
		}
		ev = domain.ToolEvent{Kind: domain.ToolKind(tc.Kind), ToolName: tc.Kind, Target: tc.Title}
	}

	t.mu.Lock()
	if t.emitted[tc.ToolCallID] {
		t.mu.Unlock()
		return
	}
	t.emitted[tc.ToolCallID] = true
	t.mu.Unlock()

	if ev.Kind == domain.ToolKindCommand && t.opts.OnCommand != nil {
		t.opts.OnCommand(ev.Target)
	}
	if t.opts.OnToolEvent != nil {
		t.opts.OnToolEvent(ev)
	}
}

// OnPermission implements acp.Handler: it asks the user through PromptOptions.OnPermission.
func (t *acpTurn) OnPermission(connCtx context.Context, req acp.PermissionRequest) acp.PermissionOutcome {
	// Updates may have carried details the request leaves out (the command,
	// the kind): fill them in from what we saw.
	if inputCommand(req.ToolCall) == "" || req.ToolCall.Kind == "" {
		t.mu.Lock()
		if seen := t.tools[req.ToolCall.ToolCallID]; seen != nil {
			if req.ToolCall.Kind == "" {
				req.ToolCall.Kind = seen.Kind
			}
			if req.ToolCall.Title == "" {
				req.ToolCall.Title = seen.Title
			}
			if len(req.ToolCall.RawInput) == 0 || inputCommand(req.ToolCall) == "" {
				if inputCommand(*seen) != "" {
					req.ToolCall.RawInput = seen.RawInput
				}
			}
			if len(req.ToolCall.Locations) == 0 {
				req.ToolCall.Locations = seen.Locations
			}
		}
		t.mu.Unlock()
	}
	cmd := toolCommand(req.ToolCall)
	// A shell call whose command we only know from its title ("Terminal")
	// cannot be checked, so the bridge never answers it by itself.
	unchecked := req.ToolCall.Kind == "execute" && inputCommand(req.ToolCall) == ""

	dreq := domain.PermissionRequest{
		Agent:    t.r.proc.agent.Title,
		Title:    strings.Trim(req.ToolCall.Title, "`"),
		ToolKind: req.ToolCall.Kind,
		Command:  cmd,
		Reason:   autoReviewReason(req.Meta, req.ToolCall.Meta),
	}
	for _, loc := range req.ToolCall.Locations {
		dreq.Paths = append(dreq.Paths, loc.Path)
	}
	if _, diff := toolDiff(req.ToolCall); diff != "" {
		dreq.Diff = diff
	}
	if t.r.guard != nil {
		if cmd != "" {
			dreq.Risky, dreq.RiskReason = t.r.guard.Check(cmd)
		}
		// Protected paths count as risky too.
		for _, p := range dreq.Paths {
			if dreq.Risky {
				break
			}
			if risky, reason := t.r.guard.Check(p); risky && strings.HasPrefix(reason, "touches protected path") {
				dreq.Risky, dreq.RiskReason = true, reason
			}
		}
	}
	// So does any file outside the topic's workspace (reading ~/.ssh is as
	// much a risk as writing it): the bridge never answers those by itself.
	if !dreq.Risky {
		t.r.mu.Lock()
		cwd := t.r.cwd
		t.r.mu.Unlock()
		for _, p := range dreq.Paths {
			if outsideDir(cwd, p) {
				dreq.Risky, dreq.RiskReason = true, "file outside the workspace: "+p
				break
			}
		}
		if !dreq.Risky && cmd != "" {
			if p := commandPathOutside(cmd, cwd); p != "" {
				dreq.Risky, dreq.RiskReason = true, "command reaches outside the workspace: "+p
			}
		}
	}
	for _, o := range req.Options {
		// Never offer "always allow" for a command the guard flags.
		if dreq.Risky && o.Kind == "allow_always" {
			continue
		}
		dreq.Options = append(dreq.Options, domain.PermissionOption{ID: o.OptionID, Name: o.Name, Kind: o.Kind})
	}

	deny := func() acp.PermissionOutcome {
		for _, o := range req.Options {
			if o.Kind == "reject_once" {
				return acp.PermissionOutcome{OptionID: o.OptionID}
			}
		}
		return acp.PermissionOutcome{Cancelled: true}
	}

	t.mu.Lock()
	t.asked[req.ToolCall.ToolCallID] = true
	if cmd != "" {
		t.asked["cmd:"+cmd] = true
	}
	t.mu.Unlock()

	if t.r.bridgeApprove[t.opts.Mode] && !dreq.Risky && !unchecked {
		for _, o := range req.Options {
			if o.Kind == "allow_once" {
				t.mu.Lock()
				t.approved[req.ToolCall.ToolCallID] = true
				t.mu.Unlock()
				return acp.PermissionOutcome{OptionID: o.OptionID}
			}
		}
	}

	if t.opts.OnPermission == nil {
		return deny()
	}

	// The prompt ends when the user answers, the turn ends, the agent exits or the timeout passes.
	ctx, cancel := context.WithTimeout(t.ctx, t.r.permissionTimeout)
	defer cancel()
	stop := context.AfterFunc(connCtx, cancel)
	defer stop()

	chosen := t.opts.OnPermission(ctx, dreq)

	// Once the user has decided, the guard leaves this tool call alone: an
	// allowed command was approved on purpose, a denied one does not run (some
	// agents still mark it in_progress or completed while declining it).
	t.mu.Lock()
	t.approved[req.ToolCall.ToolCallID] = true
	t.mu.Unlock()

	for _, o := range dreq.Options {
		if o.ID == chosen && chosen != "" {
			return acp.PermissionOutcome{OptionID: o.ID}
		}
	}
	if t.ctx.Err() != nil {
		return acp.PermissionOutcome{Cancelled: true}
	}
	return deny()
}

// outsideDir reports whether path lies outside dir. Relative paths are inside.
func outsideDir(dir, path string) bool {
	if dir == "" || path == "" || !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(dir, filepath.Clean(path))
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// systemPrefixes are paths outside a workspace that commands commonly use
// without touching anyone's files: programs, libraries and scratch space.
var systemPrefixes = []string{"/usr/", "/bin/", "/sbin/", "/lib", "/opt/", "/tmp/", "/var/tmp/", "/dev/null", "/dev/stdout", "/dev/stderr", "/proc/self/"}

// commandPathOutside returns the first path a command names that lies outside
// dir: home-relative paths, absolute paths and .. escapes, apart from
// systemPrefixes. It reads the command's words, so it can miss paths built at
// run time; it only decides when the bridge asks the user instead of answering.
func commandPathOutside(cmd, dir string) string {
	for _, word := range strings.Fields(strings.NewReplacer("'", " ", "\"", " ", "=", " ", ">", " ", "<", " ", ";", " ", "|", " ", "&", " ", "(", " ", ")", " ").Replace(cmd)) {
		lower := strings.ToLower(word)
		switch {
		case strings.HasPrefix(word, "~"), strings.HasPrefix(lower, "$home"), strings.HasPrefix(lower, "${home}"):
			return word
		case strings.HasPrefix(word, "/"):
			clean := filepath.Clean(word)
			system := false
			for _, prefix := range systemPrefixes {
				if strings.HasPrefix(clean+"/", prefix) || strings.HasPrefix(clean, prefix) {
					system = true
					break
				}
			}
			if !system && outsideDir(dir, clean) {
				return word
			}
		case strings.Contains(word, ".."):
			if dir != "" && outsideDir(dir, filepath.Join(dir, word)) {
				return word
			}
		}
	}
	return ""
}

// toolCommand pulls a shell command out of a tool call's raw input or, for
// execute calls, its title.
func toolCommand(tc acp.ToolCall) string {
	if cmd := inputCommand(tc); cmd != "" {
		return cmd
	}
	if tc.Kind == "execute" {
		return strings.TrimSpace(strings.Trim(tc.Title, "`"))
	}
	return ""
}

// inputCommand reads the command from a tool call's raw input only.
func inputCommand(tc acp.ToolCall) string {
	if len(tc.RawInput) > 0 {
		var in map[string]json.RawMessage
		if json.Unmarshal(tc.RawInput, &in) == nil {
			for _, key := range []string{"command", "cmd", "CommandLine", "script"} {
				raw, ok := in[key]
				if !ok {
					continue
				}
				var s string
				if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
				var parts []string
				if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 {
					// ["bash", "-lc", "rm -rf x"] style
					if len(parts) >= 3 && (parts[1] == "-c" || parts[1] == "-lc") {
						return parts[len(parts)-1]
					}
					return strings.Join(parts, " ")
				}
			}
		}
	}
	return ""
}

// toolDiff renders the first diff of a tool call as a unified-style diff.
func toolDiff(tc acp.ToolCall) (string, string) {
	for _, c := range tc.Content {
		if c.Type != "diff" {
			continue
		}
		old := ""
		if c.OldText != nil {
			old = *c.OldText
		}
		if old == "" {
			return c.Path, formatWriteContent(c.NewText)
		}
		return c.Path, generateGitDiff(c.Path, old, c.NewText)
	}
	return "", ""
}

// autoReviewReason extracts agy's autoReview escalation note from request metadata.
func autoReviewReason(metas ...json.RawMessage) string {
	for _, m := range metas {
		if len(m) == 0 {
			continue
		}
		var meta map[string]json.RawMessage
		if json.Unmarshal(m, &meta) != nil {
			continue
		}
		for _, key := range []string{"antigravity", "autoReview"} {
			raw, ok := meta[key]
			if !ok {
				continue
			}
			var nested map[string]interface{}
			if json.Unmarshal(raw, &nested) == nil {
				if ar, ok := nested["autoReview"]; ok {
					nested, _ = ar.(map[string]interface{})
				}
				for _, k := range []string{"reason", "trigger", "explanation", "summary"} {
					if v, ok := nested[k].(string); ok && v != "" {
						return v
					}
				}
			}
		}
	}
	return ""
}
