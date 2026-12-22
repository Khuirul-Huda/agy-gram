package agent

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// AgentSpec is a configured agent: how to start it and how its modes are named.
type AgentSpec struct {
	ACPAgent
	// Kind is "acp" (default), "agy-print" (agy -p) or "copilot-print" (plain copilot -p).
	Kind string
	// ModeAliases maps the bridge's mode names (auto, accept-edits, plan, default)
	// to this agent's own mode ids.
	ModeAliases map[string]string
	// Install is a hint shown when the binary is missing.
	Install string
	// BridgeApprove lists the bridge modes in which agent-gram answers the
	// agent's safe permission requests itself (see WithBridgeApproval).
	BridgeApprove []string
}

// openCodePermissions makes OpenCode ask before shell commands and edits, which
// it does not do by default. In "auto" the bridge answers safe requests itself.
// Set OPENCODE_CONFIG_CONTENT in AGENT_OPENCODE_ENV to replace it.
const openCodePermissions = `{"permission":{"edit":"ask","bash":"ask","webfetch":"ask"},` +
	`"agent":{"build":{"permission":{"edit":"ask","bash":"ask"}},"plan":{"permission":{"edit":"deny","bash":"ask"}},` +
	`"accept-edits":{"mode":"primary","description":"Edits files without asking, asks before shell commands",` +
	`"permission":{"edit":"allow","bash":"ask","webfetch":"ask"}}}}`

// Presets are the agents agent-gram knows how to start. Commands can be
// overridden per agent in the config (AGENT_<NAME>_COMMAND and friends).
func Presets() map[string]AgentSpec {
	return map[string]AgentSpec{
		"agy": {
			ACPAgent:    ACPAgent{Name: "agy", Title: "Antigravity", Command: "agy", Args: []string{"acp"}, StripProxy: true},
			ModeAliases: map[string]string{"accept-edits": "accept-edits", "auto": "auto", "plan": "plan", "default": "default"},
			Install:     "https://antigravity.google",
		},
		"claude": {
			ACPAgent: ACPAgent{Name: "claude", Title: "Claude Code", Command: "claude-agent-acp"},
			// Claude Code's own ids: default, acceptEdits, plan, auto, bypassPermissions.
			// Bridge "auto" runs Claude Code in its asking mode and approves safe requests.
			ModeAliases:   map[string]string{"accept-edits": "acceptEdits", "auto": "default", "plan": "plan", "default": "default"},
			BridgeApprove: []string{"auto"},
			Install:       "npm i -g @agentclientprotocol/claude-agent-acp",
		},
		"codex": {
			ACPAgent: ACPAgent{Name: "codex", Title: "Codex", Command: "codex-acp"},
			// Codex: read-only, workspace-write, agent (auto review), agent-full-access.
			// Bridge "auto" keeps Codex in read-only, where it asks before writing, and
			// approves safe requests. workspace-write would run rm -rf inside the
			// workspace without asking.
			ModeAliases:   map[string]string{"accept-edits": "workspace-write", "auto": "read-only", "plan": "read-only", "default": "read-only"},
			BridgeApprove: []string{"auto"},
			Install:       "npm i -g @agentclientprotocol/codex-acp",
		},
		"opencode": {
			ACPAgent: ACPAgent{Name: "opencode", Title: "OpenCode", Command: "opencode", Args: []string{"acp"},
				Env: []string{"OPENCODE_CONFIG_CONTENT=" + openCodePermissions}},
			// OpenCode's modes are its agents: build, plan, and accept-edits from openCodePermissions.
			ModeAliases:   map[string]string{"accept-edits": "accept-edits", "auto": "build", "plan": "plan", "default": "build"},
			BridgeApprove: []string{"auto"},
			Install:       "npm i -g opencode-ai",
		},
		"deepseek": {
			// Claude Code's harness on DeepSeek's Anthropic-compatible API, as DeepSeek documents
			// (https://api-docs.deepseek.com/guides/agent_integrations/claude_code).
			// The key comes from DEEPSEEK_API_KEY (see DeepSeekEnv).
			ACPAgent:      ACPAgent{Name: "deepseek", Title: "DeepSeek (Claude Code)", Command: "claude-agent-acp"},
			ModeAliases:   map[string]string{"accept-edits": "acceptEdits", "auto": "default", "plan": "plan", "default": "default"},
			BridgeApprove: []string{"auto"},
			Install:       "npm i -g @agentclientprotocol/claude-agent-acp",
		},
		"gemini": {
			ACPAgent: ACPAgent{Name: "gemini", Title: "Gemini CLI", Command: "gemini", Args: []string{"--acp"}},
			Install:  "npm i -g @google/gemini-cli",
		},
		"copilot": {
			ACPAgent: ACPAgent{Name: "copilot", Title: "GitHub Copilot", Command: "copilot", Args: []string{"--acp"}},
			Install:  "npm i -g @github/copilot",
		},
	}
}

// DeepSeekEnv is the environment that points Claude Code at DeepSeek.
func DeepSeekEnv(apiKey, model, smallModel, baseURL string) []string {
	if baseURL == "" {
		baseURL = "https://api.deepseek.com/anthropic"
	}
	if model == "" {
		model = "deepseek-v4-pro[1m]"
	}
	if smallModel == "" {
		smallModel = "deepseek-v4-flash"
	}
	return []string{
		"ANTHROPIC_BASE_URL=" + baseURL,
		"ANTHROPIC_AUTH_TOKEN=" + apiKey,
		"ANTHROPIC_MODEL=" + model,
		"ANTHROPIC_DEFAULT_OPUS_MODEL=" + model,
		"ANTHROPIC_DEFAULT_SONNET_MODEL=" + model,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + smallModel,
		"CLAUDE_CODE_SUBAGENT_MODEL=" + smallModel,
		// Keep the user's own Anthropic login out of this agent.
		"ANTHROPIC_API_KEY=",
	}
}

// ResolveMode maps a bridge mode name to the agent's own id via its aliases.
func (s AgentSpec) ResolveMode(mode string) string {
	if id, ok := s.ModeAliases[mode]; ok {
		return id
	}
	return mode
}

// AgentFactory builds the runner of one agent for one topic.
type AgentFactory func() domain.AgentRunner

// AgentRouter is a topic's runner: it holds one runner per agent, created on
// first use, and routes each turn to the agent the topic chose.
type AgentRouter struct {
	order     []domain.AgentInfo
	factories map[string]AgentFactory

	mu      sync.Mutex
	runners map[string]domain.AgentRunner
	busy    bool // a turn is starting or running on any agent of this topic
}

// NewAgentRouter creates a router. agents lists the agents, default first.
func NewAgentRouter(agents []domain.AgentInfo, factories map[string]AgentFactory) *AgentRouter {
	return &AgentRouter{order: agents, factories: factories, runners: map[string]domain.AgentRunner{}}
}

// Agents lists the configured agents, default first.
func (r *AgentRouter) Agents() []domain.AgentInfo {
	return append([]domain.AgentInfo(nil), r.order...)
}

func (r *AgentRouter) resolve(name string) string {
	if _, ok := r.factories[name]; ok {
		return name
	}
	if len(r.order) > 0 {
		return r.order[0].Name
	}
	return ""
}

// ForAgent returns the runner of an agent, falling back to the default agent
// for unknown names (such as an agent removed from the config).
func (r *AgentRouter) ForAgent(name string) domain.AgentRunner {
	name = r.resolve(name)
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runners[name]; ok {
		return run
	}
	f := r.factories[name]
	if f == nil {
		return nil
	}
	run := f()
	r.runners[name] = run
	return run
}

func (r *AgentRouter) started() []domain.AgentRunner {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]string, 0, len(r.runners))
	for k := range r.runners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.AgentRunner, 0, len(keys))
	for _, k := range keys {
		out = append(out, r.runners[k])
	}
	return out
}

// Execute runs the turn on the agent named in opts.Agent. A topic runs one turn
// at a time, whichever agent it uses.
func (r *AgentRouter) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	// Claim the topic first: checking IsRunning and then starting would let two
	// messages that arrive together start turns on two different agents.
	r.mu.Lock()
	if r.busy {
		r.mu.Unlock()
		return "", domain.ErrAgentBusy
	}
	r.busy = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.busy = false
		r.mu.Unlock()
	}()

	run := r.ForAgent(opts.Agent)
	if run == nil {
		return "", domain.ErrNoActiveProcess
	}
	return run.Execute(ctx, opts)
}

// GetUsage asks the default agent.
func (r *AgentRouter) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	return r.ForAgent("").GetUsage(ctx)
}

// GetAvailableModels asks the default agent.
func (r *AgentRouter) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return r.ForAgent("").GetAvailableModels(ctx)
}

// RefreshAvailableModels asks the default agent.
func (r *AgentRouter) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return r.ForAgent("").RefreshAvailableModels(ctx)
}

// CancelCurrent stops whichever agent is running a turn.
func (r *AgentRouter) CancelCurrent() bool {
	cancelled := false
	for _, run := range r.started() {
		if run.IsRunning() && run.CancelCurrent() {
			cancelled = true
		}
	}
	return cancelled
}

// IsRunning reports whether any agent of this topic is running a turn.
func (r *AgentRouter) IsRunning() bool {
	r.mu.Lock()
	busy := r.busy
	r.mu.Unlock()
	if busy {
		return true
	}
	for _, run := range r.started() {
		if run.IsRunning() {
			return true
		}
	}
	return false
}

// TitleOf returns the display name of an agent.
func TitleOf(agents []domain.AgentInfo, name string) string {
	for _, a := range agents {
		if a.Name == name {
			return a.Title
		}
	}
	if len(agents) > 0 && name == "" {
		return agents[0].Title
	}
	return strings.TrimSpace(name)
}
