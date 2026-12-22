package acp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
)

// shellAgent starts a tiny agent written as a shell script.
func shellAgent(t *testing.T, script string, timeout time.Duration) (*acp.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return acp.Start(ctx, acp.Options{Command: "sh", Args: []string{"-c", script}, InitTimeout: timeout})
}

// waitReplyN reads lines until the reply to request N arrives (session/new may come first).
const waitReply99 = `while read reply; do case "$reply" in *'"id":99'*) break;; esac; done; `
const waitReply7 = `while read reply; do case "$reply" in *'"id":7'*) break;; esac; done; `

const initOK = `read l; echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'`

func TestStartRejectsOtherProtocolVersion(t *testing.T) {
	_, err := shellAgent(t, `read l; echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":2}}'; sleep 5`, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "ACP version 2") {
		t.Fatalf("want a version error, got %v", err)
	}
}

func TestStartIgnoresNoiseOnStdout(t *testing.T) {
	conn, err := shellAgent(t, `read l; echo 'Loading plugins...'; echo '{not json'; echo '{"jsonrpc":"2.0","method":"x/unknown"}'; `+
		`echo '{"jsonrpc":"2.0","id":"abc","result":{}}'; echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'; sleep 5`, 5*time.Second)
	if err != nil {
		t.Fatalf("noise before the reply should be skipped: %v", err)
	}
	defer conn.Close()
}

func TestInitializeTimesOutOnSilentAgent(t *testing.T) {
	start := time.Now()
	_, err := shellAgent(t, `sleep 30`, time.Second)
	if err == nil {
		t.Fatal("want a timeout")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("start took %v, Close did not stop the agent", time.Since(start))
	}
}

func TestStartReportsAgentThatExitsWithStderr(t *testing.T) {
	_, err := shellAgent(t, `echo 'error: not logged in' >&2; exit 1`, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatalf("want the agent's stderr in the error, got %v", err)
	}
}

func TestCallFailsWhenAgentCrashes(t *testing.T) {
	conn, err := shellAgent(t, initOK+`; read l; exit 3`, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = conn.NewSession(ctx, "/tmp", &recorder{})
	if !errors.Is(err, acp.ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
	if conn.Alive() {
		t.Fatal("conn should report the agent as gone")
	}
}

// A tool the agent started can keep its stderr open after the agent exits;
// the connection must still notice the exit.
func TestDoneWhenChildKeepsStderrOpen(t *testing.T) {
	conn, err := shellAgent(t, initOK+`; (sleep 60 >&2 &) ; exit 0`, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case <-conn.Done():
	case <-time.After(8 * time.Second):
		t.Fatal("connection never reported the agent's exit")
	}
}

func TestUnknownAgentRequestGetsMethodNotFound(t *testing.T) {
	// The agent asks for fs/read_text_file (which the bridge does not offer) and
	// echoes our answer back as its session/new error message.
	script := initOK + `; echo '{"jsonrpc":"2.0","id":99,"method":"fs/read_text_file","params":{}}'; ` +
		waitReply99 + `code=$(echo "$reply" | grep -c '"code":-32601'); echo "{\"jsonrpc\":\"2.0\",\"id\":2,\"error\":{\"code\":1,\"message\":\"$code\"}}"; sleep 5`
	conn, err := shellAgent(t, script, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = conn.NewSession(ctx, "/tmp", &recorder{})
	if err == nil || err.Error() != "1" {
		t.Fatalf("want the agent to have received -32601, got %v", err)
	}
}

func TestPermissionForUnknownSessionIsRefused(t *testing.T) {
	script := initOK + `; echo '{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"nobody","toolCall":{"toolCallId":"x"},"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"}]}}'; ` +
		waitReply7 + `out=$(echo "$reply" | grep -c '"outcome":"cancelled"'); echo "{\"jsonrpc\":\"2.0\",\"id\":2,\"error\":{\"code\":1,\"message\":\"$out\"}}"; sleep 5`
	conn, err := shellAgent(t, script, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = conn.NewSession(ctx, "/tmp", &recorder{})
	if err == nil || err.Error() != "1" {
		t.Fatalf("a permission request for an unknown session must be cancelled, got %v", err)
	}
}
