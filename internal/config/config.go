package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds all application configurations.
type Config struct {
	TelegramBotToken string
	TelegramProxy    string
	// TelegramAPIURL points the bot at a self-hosted Bot API server (default: api.telegram.org).
	TelegramAPIURL    string
	AllowedUserIDs    map[int64]struct{}
	AgyBinPath        string
	AgyWorkingDir     string
	AgyTimeout        time.Duration
	AgyDefaultMode    string
	AgyDefaultModel   string
	VerboseThinking   bool
	CopilotBinPath    string
	CopilotWorkingDir string

	// AgySkipPermissions passes --dangerously-skip-permissions to agy. Off by default.
	AgySkipPermissions bool
	// BlockRiskyCommands stops a turn when agy starts a risky command (true by
	// default); false only sends a warning, as older versions did.
	BlockRiskyCommands bool

	// Workspaces are the shortcuts shown in the workspace menu (WORKSPACES=name:path,...).
	// When unset there is one entry for AgyWorkingDir.
	Workspaces []Workspace
	// ProtectedPaths are paths no agent command may touch (PROTECTED_PATHS=path,...).
	ProtectedPaths []string
	// EdgeTTSBin is the edge-tts binary; empty means look it up in PATH.
	EdgeTTSBin string
	// RestartCommand restarts the bot from /restart (default: pm2 restart agy-gram).
	RestartCommand string
	// MaxConcurrentTurns caps how many topics can run a turn at once (default 2, 0 = no cap).
	MaxConcurrentTurns int
	// AgyRunner picks how agy is driven: "print" (agy -p, default) or "acp" (agy acp).
	AgyRunner string
	// PermissionTimeout is how long an ACP permission prompt waits before it denies.
	PermissionTimeout time.Duration

	// Agents are the agents topics can choose with /agent, default first (AGENTS).
	Agents []AgentConfig
	// DeepSeek settings for the "deepseek" agent (Claude Code on DeepSeek's API).
	DeepSeekAPIKey     string
	DeepSeekModel      string
	DeepSeekSmallModel string
	DeepSeekBaseURL    string
}

// AgentConfig holds the per-agent overrides from AGENT_<NAME>_* variables.
// Empty fields keep the preset's value.
type AgentConfig struct {
	Name    string
	Title   string
	Command string
	Args    []string
	Env     []string
	HasArgs bool // AGENT_<NAME>_ARGS was set (possibly empty)
}

// Workspace is a named working directory offered in the workspace menu.
type Workspace struct {
	Name string
	Path string
}

// Load loads configuration from environment variables and optional .env file.
func Load() (*Config, error) {
	// Load .env if present, overwriting cached process env variables
	_ = godotenv.Overload()

	token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	if token == "" {
		return nil, errors.New("TELEGRAM_BOT_TOKEN environment variable is required")
	}

	allowedIDsStr := os.Getenv("ALLOWED_USER_IDS")
	allowedUserIDs, err := parseAllowedUserIDs(allowedIDsStr)
	if err != nil {
		return nil, fmt.Errorf("invalid ALLOWED_USER_IDS: %w", err)
	}

	agyBinPath := getEnvOrDefault("AGY_BIN_PATH", "agy")
	agyWorkingDir := getEnvOrDefault("AGY_WORKING_DIR", os.Getenv("HOME"))
	if agyWorkingDir == "" {
		agyWorkingDir = "."
	}

	timeoutMinutes, err := strconv.Atoi(getEnvOrDefault("AGY_TIMEOUT_MINUTES", "0"))
	var agyTimeout time.Duration
	if err == nil && timeoutMinutes > 0 {
		agyTimeout = time.Duration(timeoutMinutes) * time.Minute
	} else {
		agyTimeout = 0 // 0 means no timeout (disabled)
	}

	defaultMode := getEnvOrDefault("AGY_DEFAULT_MODE", "auto")
	defaultModel := strings.TrimSpace(os.Getenv("AGY_DEFAULT_MODEL"))

	verboseThinking := parseBool(os.Getenv("AGY_VERBOSE_THINKING"))

	telegramProxy := strings.TrimSpace(os.Getenv("TELEGRAM_PROXY"))
	if telegramProxy == "" {
		telegramProxy = strings.TrimSpace(os.Getenv("HTTPS_PROXY"))
	}

	riskyMode := strings.ToLower(getEnvOrDefault("AGY_RISKY_COMMANDS", "block"))
	if riskyMode != "block" && riskyMode != "warn" {
		return nil, fmt.Errorf("invalid AGY_RISKY_COMMANDS %q: use block or warn", riskyMode)
	}

	if abs, absErr := filepath.Abs(agyWorkingDir); absErr == nil {
		agyWorkingDir = abs
	}

	workspaces, err := parseWorkspaces(os.Getenv("WORKSPACES"), agyWorkingDir)
	if err != nil {
		return nil, fmt.Errorf("invalid WORKSPACES: %w", err)
	}

	maxTurns, err := strconv.Atoi(getEnvOrDefault("MAX_CONCURRENT_TURNS", "2"))
	if err != nil || maxTurns < 0 {
		return nil, fmt.Errorf("invalid MAX_CONCURRENT_TURNS %q: use a whole number, 0 for no cap", os.Getenv("MAX_CONCURRENT_TURNS"))
	}

	agyRunnerMode := strings.ToLower(getEnvOrDefault("AGY_RUNNER", "print"))
	if agyRunnerMode != "print" && agyRunnerMode != "acp" {
		return nil, fmt.Errorf("invalid AGY_RUNNER %q: use print or acp", agyRunnerMode)
	}
	permSeconds, err := strconv.Atoi(getEnvOrDefault("PERMISSION_TIMEOUT_SECONDS", "300"))
	if err != nil || permSeconds <= 0 {
		return nil, fmt.Errorf("invalid PERMISSION_TIMEOUT_SECONDS %q", os.Getenv("PERMISSION_TIMEOUT_SECONDS"))
	}

	agents, err := parseAgents(getEnvOrDefault("AGENTS", "agy,copilot-print"), os.Getenv("DEFAULT_AGENT"), os.Getenv)
	if err != nil {
		return nil, err
	}

	copilotBinPath := getEnvOrDefault("COPILOT_BIN_PATH", "copilot")
	copilotWorkingDir := getEnvOrDefault("COPILOT_WORKING_DIR", agyWorkingDir)

	return &Config{
		TelegramBotToken:  token,
		TelegramProxy:     telegramProxy,
		TelegramAPIURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("TELEGRAM_API_URL")), "/"),
		AllowedUserIDs:    allowedUserIDs,
		AgyBinPath:        agyBinPath,
		AgyWorkingDir:     agyWorkingDir,
		AgyTimeout:        agyTimeout,
		AgyDefaultMode:    defaultMode,
		AgyDefaultModel:   defaultModel,
		VerboseThinking:   verboseThinking,
		CopilotBinPath:    copilotBinPath,
		CopilotWorkingDir: copilotWorkingDir,

		AgySkipPermissions: parseBool(os.Getenv("AGY_SKIP_PERMISSIONS")),
		BlockRiskyCommands: riskyMode == "block",

		Workspaces:     workspaces,
		ProtectedPaths: splitList(os.Getenv("PROTECTED_PATHS")),
		EdgeTTSBin:     strings.TrimSpace(os.Getenv("EDGE_TTS_BIN")),
		RestartCommand: getEnvOrDefault("RESTART_COMMAND", "pm2 restart agy-gram"),

		MaxConcurrentTurns: maxTurns,
		AgyRunner:          agyRunnerMode,
		PermissionTimeout:  time.Duration(permSeconds) * time.Second,

		Agents:             agents,
		DeepSeekAPIKey:     strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")),
		DeepSeekModel:      strings.TrimSpace(os.Getenv("DEEPSEEK_MODEL")),
		DeepSeekSmallModel: strings.TrimSpace(os.Getenv("DEEPSEEK_SMALL_MODEL")),
		DeepSeekBaseURL:    strings.TrimSpace(os.Getenv("DEEPSEEK_BASE_URL")),
	}, nil
}

// IsUserAllowed checks if a Telegram user ID is whitelisted.
func (c *Config) IsUserAllowed(userID int64) bool {
	if len(c.AllowedUserIDs) == 0 {
		return false
	}
	_, ok := c.AllowedUserIDs[userID]
	return ok
}

func parseAllowedUserIDs(raw string) (map[int64]struct{}, error) {
	result := make(map[int64]struct{})
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return result, nil
	}

	parts := strings.Split(raw, ",")
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		id, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid user id '%s': %w", trimmed, err)
		}
		result[id] = struct{}{}
	}

	return result, nil
}

func getEnvOrDefault(key, fallback string) string {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return fallback
	}
	return val
}

func parseBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// parseWorkspaces reads "name:path,name:path". The first colon splits name and path.
func parseWorkspaces(raw, fallbackDir string) ([]Workspace, error) {
	var out []Workspace
	for _, item := range splitList(raw) {
		name, path, ok := strings.Cut(item, ":")
		name, path = strings.TrimSpace(name), strings.TrimSpace(path)
		if !ok || name == "" || path == "" {
			return nil, fmt.Errorf("entry %q must look like name:/absolute/path", item)
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("path in %q must be absolute", item)
		}
		out = append(out, Workspace{Name: name, Path: filepath.Clean(path)})
	}
	if len(out) == 0 {
		out = []Workspace{{Name: "Home", Path: fallbackDir}}
	}
	return out, nil
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var validAgentName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// KnownAgents are the agent names with built-in presets.
var KnownAgents = map[string]bool{
	"agy": true, "claude": true, "codex": true, "opencode": true, "deepseek": true,
	"gemini": true, "copilot": true, "copilot-print": true,
}

// parseAgents reads AGENTS=a,b,c plus AGENT_<NAME>_COMMAND, _ARGS, _ENV (KEY=VALUE
// pairs separated by ";") and _TITLE. An agent without a preset needs a COMMAND.
func parseAgents(list, defaultAgent string, getenv func(string) string) ([]AgentConfig, error) {
	var out []AgentConfig
	seen := map[string]bool{}
	for _, name := range splitList(list) {
		name = strings.ToLower(name)
		if !validAgentName.MatchString(name) {
			return nil, fmt.Errorf("agent name %q in AGENTS: use letters, digits, - or _", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		key := "AGENT_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name)) + "_"
		ac := AgentConfig{
			Name:    name,
			Title:   strings.TrimSpace(getenv(key + "TITLE")),
			Command: strings.TrimSpace(getenv(key + "COMMAND")),
		}
		if raw, ok := lookup(getenv, key+"ARGS"); ok {
			ac.HasArgs = true
			ac.Args = strings.Fields(raw)
		}
		for _, kv := range strings.Split(getenv(key+"ENV"), ";") {
			if kv = strings.TrimSpace(kv); kv != "" {
				if !strings.Contains(kv, "=") {
					return nil, fmt.Errorf("invalid %sENV entry %q: use KEY=VALUE", key, kv)
				}
				ac.Env = append(ac.Env, kv)
			}
		}
		if !KnownAgents[name] && ac.Command == "" {
			return nil, fmt.Errorf("agent %q has no preset: set %sCOMMAND (and %sARGS) to the command that starts its ACP server", name, key, key)
		}
		out = append(out, ac)
	}
	if len(out) == 0 {
		return nil, errors.New("AGENTS lists no agent")
	}
	if d := strings.ToLower(strings.TrimSpace(defaultAgent)); d != "" {
		idx := -1
		for i, a := range out {
			if a.Name == d {
				idx = i
			}
		}
		if idx < 0 {
			return nil, fmt.Errorf("DEFAULT_AGENT %q is not in AGENTS", d)
		}
		// Move the default to the front and keep the others in the listed order.
		def := out[idx]
		out = append(append([]AgentConfig{def}, out[:idx]...), out[idx+1:]...)
	}
	return out, nil
}

func lookup(getenv func(string) string, key string) (string, bool) {
	if getenv == nil {
		return "", false
	}
	if v, ok := os.LookupEnv(key); ok {
		return v, true
	}
	v := getenv(key)
	return v, v != ""
}
