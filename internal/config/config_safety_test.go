package config

import (
	"strings"
	"testing"
)

func TestLoadSafetyDefaults(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "x")
	t.Setenv("AGY_SKIP_PERMISSIONS", "")
	t.Setenv("AGY_RISKY_COMMANDS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AgySkipPermissions {
		t.Error("skip-permissions must be off by default")
	}
	if !cfg.BlockRiskyCommands {
		t.Error("risky commands must be blocked by default")
	}
}

func TestLoadRiskyCommandsMode(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "x")

	t.Setenv("AGY_RISKY_COMMANDS", "warn")
	cfg, err := Load()
	if err != nil || cfg.BlockRiskyCommands {
		t.Fatalf("warn mode: cfg=%+v err=%v", cfg, err)
	}

	t.Setenv("AGY_RISKY_COMMANDS", "ignore")
	if _, err := Load(); err == nil {
		t.Error("expected an error for an unknown AGY_RISKY_COMMANDS value")
	}
}

func TestParseWorkspaces(t *testing.T) {
	ws, err := parseWorkspaces("Home:/home/me, My App:/home/me/repo/app/ ", "/fallback")
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 || ws[1].Name != "My App" || ws[1].Path != "/home/me/repo/app" {
		t.Errorf("unexpected workspaces %+v", ws)
	}

	ws, err = parseWorkspaces("", "/fallback")
	if err != nil || len(ws) != 1 || ws[0].Path != "/fallback" {
		t.Errorf("expected a single fallback workspace, got %+v (%v)", ws, err)
	}

	for _, bad := range []string{"noColon", "rel:relative/path", ":/x", "name:"} {
		if _, err := parseWorkspaces(bad, "/f"); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestLoadProtectedPathsAndRestart(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "x")
	t.Setenv("PROTECTED_PATHS", "/srv/a, /srv/b")
	t.Setenv("RESTART_COMMAND", "")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ProtectedPaths) != 2 || cfg.ProtectedPaths[1] != "/srv/b" {
		t.Errorf("unexpected protected paths %v", cfg.ProtectedPaths)
	}
	if cfg.RestartCommand != "pm2 restart agy-gram" {
		t.Errorf("unexpected default restart command %q", cfg.RestartCommand)
	}
}

func TestParseAgents(t *testing.T) {
	env := map[string]string{
		"AGENT_CLAUDE_ENV":         "FOO=1; BAR=two",
		"AGENT_MYBOT_COMMAND":      "/opt/mybot",
		"AGENT_MYBOT_ARGS":         "--acp --fast",
		"AGENT_MYBOT_TITLE":        "My Bot",
		"AGENT_COPILOT_PRINT_ARGS": "",
	}
	get := func(k string) string { return env[k] }

	agents, err := parseAgents("claude, codex,mybot,claude", "codex", get)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 3 || agents[0].Name != "codex" || agents[1].Name != "claude" || agents[2].Name != "mybot" {
		t.Fatalf("expected codex first, the rest in order and duplicates dropped, got %+v", agents)
	}
	if _, err := parseAgents("my bot", "", get); err == nil {
		t.Error("an agent name with a space must be refused")
	}
	for _, a := range agents {
		switch a.Name {
		case "claude":
			if len(a.Env) != 2 || a.Env[1] != "BAR=two" {
				t.Errorf("claude env %v", a.Env)
			}
		case "mybot":
			if a.Command != "/opt/mybot" || len(a.Args) != 2 || a.Title != "My Bot" || !a.HasArgs {
				t.Errorf("mybot %+v", a)
			}
		}
	}

	if _, err := parseAgents("unknownbot", "", get); err == nil || !strings.Contains(err.Error(), "AGENT_UNKNOWNBOT_COMMAND") {
		t.Errorf("an agent without preset or command must fail clearly, got %v", err)
	}
	if _, err := parseAgents("claude", "codex", get); err == nil {
		t.Error("DEFAULT_AGENT must be one of AGENTS")
	}
	if _, err := parseAgents("claude", "", func(k string) string {
		if k == "AGENT_CLAUDE_ENV" {
			return "novalue"
		}
		return ""
	}); err == nil {
		t.Error("an ENV entry without = must fail")
	}
}

func TestLoadDefaultAgentsKeepOldBehaviour(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "x")
	t.Setenv("AGENTS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 2 || cfg.Agents[0].Name != "agy" || cfg.Agents[1].Name != "copilot-print" {
		t.Errorf("default agents should match the old agy/copilot switch, got %+v", cfg.Agents)
	}
}
