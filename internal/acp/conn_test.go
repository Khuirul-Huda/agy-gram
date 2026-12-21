package acp_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
	"github.com/Khuirul-Huda/agy-gram/internal/acp/acptest"
)

func TestMain(m *testing.M) {
	acptest.MaybeRunFakeAgent()
	os.Exit(m.Run())
}

type recorder struct {
	mu      sync.Mutex
	text    strings.Builder
	thought strings.Builder
	tools   []acp.SessionUpdate
	choose  string
	asked   []acp.PermissionRequest
}

func (r *recorder) OnUpdate(u acp.SessionUpdate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch u.SessionUpdate {
	case "agent_message_chunk":
		r.text.WriteString(u.ChunkText())
	case "agent_thought_chunk":
		r.thought.WriteString(u.ChunkText())
	case "tool_call", "tool_call_update":
		r.tools = append(r.tools, u)
	}
}

func (r *recorder) OnPermission(ctx context.Context, req acp.PermissionRequest) acp.PermissionOutcome {
	r.mu.Lock()
	r.asked = append(r.asked, req)
	choose := r.choose
	r.mu.Unlock()
	if choose == "" {
		return acp.PermissionOutcome{Cancelled: true}
	}
	return acp.PermissionOutcome{OptionID: choose}
}

func start(t *testing.T) *acp.Conn {
	t.Helper()
	bin, env := acptest.Command()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := acp.Start(ctx, acp.Options{Command: bin, Env: env})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestPromptStreamsTextThoughtsAndTools(t *testing.T) {
	conn := start(t)
	ctx := context.Background()
	rec := &recorder{}

	setup, err := conn.NewSession(ctx, t.TempDir(), rec)
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.Prompt(ctx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: "please edit"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "end_turn" {
		t.Errorf("stop reason %q", res.StopReason)
	}
	if rec.text.String() != "Changed the greeting." || rec.thought.String() != "I should change the greeting." {
		t.Errorf("text=%q thought=%q", rec.text.String(), rec.thought.String())
	}
	if len(rec.tools) != 2 || rec.tools[0].Kind != "edit" {
		t.Fatalf("unexpected tool updates %+v", rec.tools)
	}
	diff := rec.tools[1].ToolContent()
	if len(diff) != 1 || diff[0].Type != "diff" || diff[0].NewText != "halo" {
		t.Errorf("unexpected diff content %+v", diff)
	}
}

func TestPermissionRoundTrip(t *testing.T) {
	conn := start(t)
	ctx := context.Background()

	for _, tc := range []struct{ choose, want string }{
		{"allow", "ran it (allow)"},
		{"reject", "skipped (selected)"},
		{"", "skipped (cancelled)"},
	} {
		rec := &recorder{choose: tc.choose}
		setup, err := conn.NewSession(ctx, t.TempDir(), rec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Prompt(ctx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: "ask first"}}); err != nil {
			t.Fatal(err)
		}
		if got := rec.text.String(); got != tc.want {
			t.Errorf("choose %q: got %q, want %q", tc.choose, got, tc.want)
		}
		if len(rec.asked) != 1 || len(rec.asked[0].Options) != 3 || !strings.Contains(string(rec.asked[0].ToolCall.RawInput), "rm -rf build") {
			t.Errorf("unexpected permission request %+v", rec.asked)
		}
	}
}

func TestCancelEndsTurn(t *testing.T) {
	conn := start(t)
	ctx := context.Background()
	setup, err := conn.NewSession(ctx, t.TempDir(), &recorder{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = conn.Cancel(setup.SessionID)
	}()
	res, err := conn.Prompt(ctx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: "slow"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "cancelled" {
		t.Errorf("expected cancelled, got %q", res.StopReason)
	}
}

func TestModesModelsAndResume(t *testing.T) {
	conn := start(t)
	ctx := context.Background()
	rec := &recorder{}
	setup, err := conn.NewSession(ctx, t.TempDir(), rec)
	if err != nil {
		t.Fatal(err)
	}

	id, ok := setup.MatchMode("accept-edits")
	if !ok || id != "acceptEdits" {
		t.Fatalf("MatchMode(accept-edits) = %q, %v", id, ok)
	}
	if _, ok := setup.MatchMode("auto"); ok {
		t.Error("auto is not offered by this agent")
	}
	if err := conn.SetMode(ctx, setup, id); err != nil {
		t.Fatal(err)
	}
	if len(setup.Models()) != 2 {
		t.Fatalf("models %+v", setup.Models())
	}
	if err := conn.SetModel(ctx, setup, "fake-large"); err != nil {
		t.Fatal(err)
	}

	// A second connection (as after a restart) reopens the session by id.
	conn2 := start(t)
	rec2 := &recorder{}
	if _, err := conn2.OpenSession(ctx, setup.SessionID, t.TempDir(), rec2); err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if _, err := conn2.Prompt(ctx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: "status"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec2.text.String(), "session="+setup.SessionID) {
		t.Errorf("unexpected reply %q", rec2.text.String())
	}
	if _, err := conn2.OpenSession(ctx, "unknown", t.TempDir(), rec2); err == nil {
		t.Error("expected an error for an unknown session")
	}
}

func TestAgentExitFailsPendingCalls(t *testing.T) {
	conn := start(t)
	ctx := context.Background()
	setup, err := conn.NewSession(ctx, t.TempDir(), &recorder{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = conn.Close()
	}()
	_, err = conn.Prompt(ctx, setup.SessionID, []acp.ContentBlock{{Type: "text", Text: "slow"}})
	if err == nil {
		t.Fatal("expected an error when the agent exits mid-turn")
	}
	if conn.Alive() {
		t.Error("connection should report the agent as gone")
	}
}

func TestStartFailsForMissingBinary(t *testing.T) {
	_, err := acp.Start(context.Background(), acp.Options{Command: "/nonexistent/agent"})
	if err == nil {
		t.Fatal("expected an error")
	}
}
