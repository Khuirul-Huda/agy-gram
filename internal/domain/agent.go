package domain

import (
	"context"
	"time"
)

// ToolKind classifies the type of tool operation performed by an agent.
type ToolKind string

const (
	ToolKindCommand  ToolKind = "command"
	ToolKindRead     ToolKind = "read"
	ToolKindEdit     ToolKind = "edit"
	ToolKindWrite    ToolKind = "write"
	ToolKindQuestion ToolKind = "question"
)

// ToolEvent represents a structured agent tool execution event.
type ToolEvent struct {
	Kind     ToolKind
	ToolName string
	Target   string // file path, command string, or question text
	Detail   string // diff, description, options, or parameter details
}

// PromptOptions holds options for sending a prompt to Antigravity CLI.
type PromptOptions struct {
	// Agent names the agent that runs the turn ("" = default agent).
	Agent           string
	Prompt          string
	ContinueSession bool
	ConversationID  string
	Workspace       string
	Mode            string
	Model           string
	Effort          string
	VerboseThinking bool
	OnCommand       func(cmd string)
	OnFileEdit      func(toolName, targetFile, diff string)
	OnFileRead      func(targetFile string)
	OnToolEvent     func(event ToolEvent)
	OnThinking      func(thinking string)
	OnTextDelta     func(delta string)
	OnConversation  func(conversationID string)
	OnQuestion      func(question string, options []string, isMulti bool)
	// OnDeniedActions receives the actions agy refused to take without approval
	// (reported by headless runs when --dangerously-skip-permissions is off).
	OnDeniedActions func(actions []string)
	// OnRiskyCommand is called when the command guard flags a command but is set to warn only.
	OnRiskyCommand func(cmd, reason string)
	// OnPermission asks the user to approve a tool call (ACP agents only). It
	// blocks until the user answers or ctx ends, and returns the chosen option
	// ID; "" means deny.
	OnPermission func(ctx context.Context, req PermissionRequest) string
}

// PermissionOption is one answer to a permission request.
// Kind is allow_once, allow_always, reject_once or reject_always.
type PermissionOption struct {
	ID   string
	Name string
	Kind string
}

// IsAllow reports whether choosing this option lets the tool run.
func (o PermissionOption) IsAllow() bool {
	return o.Kind == "allow_once" || o.Kind == "allow_always"
}

// PermissionRequest describes a tool call an agent wants to make.
type PermissionRequest struct {
	Agent      string
	Title      string
	ToolKind   string // execute, edit, delete, read, fetch, ...
	Command    string // for execute
	Paths      []string
	Diff       string
	Reason     string // why the agent escalated, when it says
	Risky      bool   // the command guard flagged it
	RiskReason string
	Options    []PermissionOption
}

// CommandChecker decides whether a shell command is too risky to let run.
type CommandChecker interface {
	Check(cmd string) (risky bool, reason string)
}

// SystemStatus represents host hardware and resource utilization metrics.
type SystemStatus struct {
	Uptime      string
	CPUModel    string
	MemoryUsage string
	SwapUsage   string
	DiskUsage   string
	AgentStatus string
}

// SessionRecord represents a saved session in history.
type SessionRecord struct {
	ConversationID string
	Title          string
	Workspace      string
	Mode           string
	Model          string
	Effort         string
	UpdatedAt      time.Time
}

// UsageBucket represents an individual quota limit window (e.g. 5-hour or weekly).
type UsageBucket struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	Window            string    `json:"window"`
	RemainingFraction float64   `json:"remaining_fraction"`
	ResetTime         time.Time `json:"reset_time"`
}

// UsageGroup represents a group of models sharing a quota bucket (e.g. Gemini, Claude & GPT).
type UsageGroup struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Buckets     []UsageBucket `json:"buckets"`
}

// QuotaInfo represents the parsed quota and rate limit status from agy.
type QuotaInfo struct {
	Description string       `json:"description"`
	Groups      []UsageGroup `json:"groups"`
}

// ModelInfo represents an AI model option available in the backend.
type ModelInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AgentRunner executes Antigravity CLI commands.
type AgentRunner interface {
	Execute(ctx context.Context, opts PromptOptions) (string, error)
	GetUsage(ctx context.Context) (*QuotaInfo, error)
	GetAvailableModels(ctx context.Context) ([]ModelInfo, error)
	RefreshAvailableModels(ctx context.Context) ([]ModelInfo, error)
	CancelCurrent() bool
	IsRunning() bool
}

// TopicRunners hands out one runner per chat topic, so topics can run turns
// side by side. The key is the same "chatID:threadID" key sessions use; ""
// is the default (non-topic) runner.
type TopicRunners interface {
	ForTopic(key string) AgentRunner
}

// AgentInfo describes an agent a topic can talk to.
type AgentInfo struct {
	Name  string
	Title string
}

// AgentRouter is a topic's runner when several agents are configured: it routes
// each turn to the agent named in PromptOptions.Agent.
type AgentRouter interface {
	AgentRunner
	// ForAgent returns the runner of one agent ("" = default).
	ForAgent(name string) AgentRunner
	// Agents lists the configured agents, default first.
	Agents() []AgentInfo
}

// SessionManager manages conversation state, workspaces, and active agent configuration.
type SessionManager interface {
	ShouldContinue() bool
	SetContinue(shouldContinue bool)
	GetConversationID() string
	SetConversationID(convID string)
	GetWorkspace() string
	SetWorkspace(dir string)
	GetLastUserID() int64
	SetLastUserID(userID int64)
	GetMode() string
	SetMode(mode string)
	GetModel() string
	SetModel(model string)
	GetEffort() string
	SetEffort(effort string)
	GetAgent() string
	SetAgent(name string)
	GetLanguage() string
	SetLanguage(lang string)
	IsThinkingEnabled() bool
	SetThinkingEnabled(enabled bool)
	GetLastDeliveredStepIndex() int
	SetLastDeliveredStepIndex(stepIndex int)
	Reset()
	ListSessions(limit int) ([]SessionRecord, error)
	SwitchSession(convID string) error
	ForTopic(chatID int64, threadID int) SessionManager
}

// MetricsCollector collects host system resource metrics.
type MetricsCollector interface {
	Collect() (*SystemStatus, error)
}
