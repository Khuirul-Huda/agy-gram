package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// writeFakeAgy writes a shell script that prints the given stream-json lines and then
// sleeps, standing in for an agy process that is busy running a command.
func writeFakeAgy(t *testing.T, lines []string, sleepSeconds int) string {
	t.Helper()
	dir := t.TempDir()
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	for _, l := range lines {
		sb.WriteString("printf '%s\\n' '" + l + "'\n")
	}
	if sleepSeconds > 0 {
		sb.WriteString("sleep " + itoa(sleepSeconds) + "\n")
	}
	path := filepath.Join(dir, "agy")
	if err := os.WriteFile(path, []byte(sb.String()), 0755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	return path
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

const riskyStep = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"rm --recursive --force /srv/data"}}}}`

func TestRunnerBlocksRiskyCommandAndStopsTurn(t *testing.T) {
	bin := writeFakeAgy(t, []string{riskyStep}, 20)
	r := NewRunner(bin, t.TempDir(), time.Minute)

	start := time.Now()
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "clean up"})
	if time.Since(start) > 5*time.Second {
		t.Fatalf("expected the turn to stop right away, took %v", time.Since(start))
	}

	var blocked *domain.BlockedCommandError
	if !errors.As(err, &blocked) {
		t.Fatalf("expected BlockedCommandError, got %v", err)
	}
	if !strings.Contains(blocked.Command, "rm --recursive") {
		t.Errorf("unexpected blocked command %q", blocked.Command)
	}
	if r.IsRunning() {
		t.Error("runner should be idle after a blocked turn")
	}
}

func TestRunnerWarnModeOnlyNotifies(t *testing.T) {
	result := `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"done"}}`
	bin := writeFakeAgy(t, []string{riskyStep, result}, 0)
	r := NewRunner(bin, t.TempDir(), time.Minute, WithCommandGuard(NewCommandGuard(nil), false))

	var warned string
	out, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt:         "clean up",
		OnRiskyCommand: func(cmd, reason string) { warned = cmd },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "done" {
		t.Errorf("expected output 'done', got %q", out)
	}
	if warned == "" {
		t.Error("expected OnRiskyCommand to be called in warn mode")
	}
}

func TestRunnerReportsDeniedActions(t *testing.T) {
	result := `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"partly done","denied_actions":[{"tool":"run_command","command":"sudo apt install foo"}]}}`
	bin := writeFakeAgy(t, []string{result}, 0)
	r := NewRunner(bin, t.TempDir(), time.Minute)

	var denied []string
	_, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt:          "install foo",
		OnDeniedActions: func(a []string) { denied = a },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(denied) != 1 || !strings.Contains(denied[0], "sudo apt install foo") {
		t.Errorf("unexpected denied actions %v", denied)
	}
}

func TestBuildArgsSkipPermissionsIsOptIn(t *testing.T) {
	opts := domain.PromptOptions{Prompt: "hi"}

	args := strings.Join(NewRunner("agy", ".", 0).buildArgs(opts), " ")
	if strings.Contains(args, "--dangerously-skip-permissions") {
		t.Errorf("skip-permissions must be off by default, got args: %s", args)
	}

	args = strings.Join(NewRunner("agy", ".", 0, WithSkipPermissions(true)).buildArgs(opts), " ")
	if !strings.Contains(args, "--dangerously-skip-permissions") {
		t.Errorf("expected skip-permissions when enabled, got args: %s", args)
	}
}

func TestParseDeniedActions(t *testing.T) {
	cases := map[string][]string{
		``:                      nil,
		`null`:                  nil,
		`["run_command: rm x"]`: {"run_command: rm x"},
		`[{"tool":"write_file","path":"/etc/hosts"}]`: {"write_file · /etc/hosts"},
		`[{"weird":1}]`: {`{"weird":1}`},
	}
	for raw, want := range cases {
		got := parseDeniedActions([]byte(raw))
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("parseDeniedActions(%s) = %v, want %v", raw, got, want)
		}
	}
}
