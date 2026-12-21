package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds all application configurations.
type Config struct {
	TelegramBotToken  string
	TelegramProxy     string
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

	copilotBinPath := getEnvOrDefault("COPILOT_BIN_PATH", "copilot")
	copilotWorkingDir := getEnvOrDefault("COPILOT_WORKING_DIR", agyWorkingDir)

	return &Config{
		TelegramBotToken:  token,
		TelegramProxy:     telegramProxy,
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
