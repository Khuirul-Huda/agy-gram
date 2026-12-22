package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

func TestRunnerTimeoutKillsChildProcesses(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := "#!/bin/sh\nsleep 60 &\necho $! > " + pidFile + "\nwait\n"
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	r := NewRunner(bin, dir, 500*time.Millisecond)
	start := time.Now()
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "long"})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected a timeout error, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("timeout took too long: %v", time.Since(start))
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid not written: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	for i := 0; i < 50; i++ {
		if syscall.Kill(pid, 0) != nil || isZombie(pid) {
			return // child is gone (a zombie is dead, it only waits to be reaped)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child process %d outlived the timeout", pid)
}

func TestBuildArgsNeverUsesContinueFlag(t *testing.T) {
	r := NewRunner("agy", ".", 0)
	args := r.buildArgs(domain.PromptOptions{Prompt: "hi", ContinueSession: true})
	for _, a := range args {
		if a == "-c" {
			t.Fatalf("-c must not be used, it can pick another topic's conversation: %v", args)
		}
	}
	args = r.buildArgs(domain.PromptOptions{Prompt: "hi", ConversationID: "abc"})
	if !strings.Contains(strings.Join(args, " "), "--conversation abc") {
		t.Fatalf("expected --conversation abc in %v", args)
	}
}

func TestTruncateSnippetKeepsRunesWhole(t *testing.T) {
	got := truncateSnippet("ééééé", 3)
	if !strings.HasPrefix(got, "ééé") || !strings.Contains(got, "dipotong") {
		t.Errorf("unexpected %q", got)
	}
}

func isZombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}
