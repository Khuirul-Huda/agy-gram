package config

import "testing"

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
