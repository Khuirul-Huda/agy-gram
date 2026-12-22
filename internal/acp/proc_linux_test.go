//go:build linux

package acp_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
)

const parentFlag = "ACPTEST_PARENT_PIDFILE"

// runAsParent makes the test binary start an agent and wait, like the bot does,
// so the test can kill it and look at the agent.
func runAsParent() {
	pidfile := os.Getenv(parentFlag)
	if pidfile == "" {
		return
	}
	_, _ = acp.Start(context.Background(), acp.Options{
		Command:     "sh",
		Args:        []string{"-c", "echo $$ > " + pidfile + "; exec sleep 60"},
		InitTimeout: time.Minute,
	})
	os.Exit(0)
}

func init() { runAsParent() }

func TestAgentDiesWithTheBot(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "agent.pid")
	parent := exec.Command(os.Args[0], "-test.run=^$")
	parent.Env = append(os.Environ(), parentFlag+"="+pidfile)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for i := 0; i < 100 && pid == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		if b, err := os.ReadFile(pidfile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	if pid == 0 {
		t.Fatal("agent never started")
	}
	_ = parent.Process.Kill() // the bot crashes or is SIGKILLed
	_ = parent.Wait()
	for i := 0; i < 40; i++ {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("the agent outlived the bot")
}
