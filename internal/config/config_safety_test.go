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
