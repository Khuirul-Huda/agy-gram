//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/e2e/mockllm"
)

// TestProbe prints what an agent advertises (AGENT_PROBE=codex|opencode|claude).
func TestProbe(t *testing.T) {
	name := os.Getenv("AGENT_PROBE")
	if name == "" {
		t.Skip("set AGENT_PROBE")
	}
	var tc *agentCase
	for i := range cases {
		if cases[i].name == name {
			tc = &cases[i]
		}
	}
	if tc == nil {
		t.Fatalf("unknown agent %s", name)
	}
	mock := mockllm.Start()
	defer mock.Close()
	home, ws := t.TempDir(), t.TempDir()
	spec := agent.Presets()[tc.name]
	env := append(append(append(os.Environ(), spec.Env...), baseEnv(home)...), tc.setup(t, mock.URL, home, ws)...)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := acp.Start(ctx, acp.Options{Command: findBin(tc.bin), Args: spec.Args, Env: env, Dir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	b, _ := json.MarshalIndent(conn.Init, "", " ")
	t.Logf("init: %s", b)
	setup, err := conn.NewSession(ctx, ws, nil)
	if err != nil {
		t.Fatalf("new session: %v\n%s", err, conn.Stderr())
	}
	b, _ = json.MarshalIndent(setup, "", " ")
	t.Logf("setup: %s", strings.ReplaceAll(string(b), filepath.Clean(ws), "<ws>"))
}
