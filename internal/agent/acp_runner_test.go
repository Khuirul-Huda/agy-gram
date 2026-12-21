package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/acp"
	"github.com/Khuirul-Huda/agy-gram/internal/acp/acptest"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

func TestMain(m *testing.M) {
	acptest.MaybeRunFakeAgent()
	os.Exit(m.Run())
}

func newFakeACPRunner(t *testing.T, opts ...ACPRunnerOption) (*ACPRunner, *ACPProcess) {
	t.Helper()
	bin, env := acptest.Command()
	// agentEnv adds os.Environ itself, so pass only the flag.
	var flag []string
	for _, e := range env {
		if strings.HasPrefix(e, "ACPTEST_FAKE_AGENT=") {
			flag = append(flag, e)
		}
	}
	proc := NewACPProcess(ACPAgent{Name: "fake", Title: "Fake Agent", Command: bin, Env: flag}, t.TempDir())
	t.Cleanup(proc.Close)
	return NewACPRunner(proc, t.TempDir(), time.Minute, opts...), proc
}

func TestACPRunnerBasicTurnAndSessionReuse(t *testing.T) {
	r, _ := newFakeACPRunner(t)

	var convID string
	var deltas []string
	opts := domain.PromptOptions{
		Prompt:         "hello",
		OnConversation: func(id string) { convID = id },
		OnTextDelta:    func(d string) { deltas = append(deltas, d) },
	}
	out, err := r.Execute(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if out != "you said: hello" || len(deltas) != 2 {
		t.Errorf("out=%q deltas=%v", out, deltas)
	}
	if convID == "" {
		t.Fatal("expected the new session id to be reported")
	}

	// Same conversation id: the same session is reused.
	out, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "status", ConversationID: convID, Mode: "accept-edits", Model: "fake-large"})
	if err != nil {
		t.Fatal(err)
	}
	want := "session=" + convID + " mode=acceptEdits model=fake-large"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}

	// No conversation id (after /new): a fresh session.
	var second string
	_, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "hi", OnConversation: func(id string) { second = id }})
	if err != nil {
		t.Fatal(err)
	}
	if second == "" || second == convID {
		t.Errorf("expected a new session after reset, got %q (old %q)", second, convID)
	}
}

func TestACPRunnerResumesAfterAgentRestart(t *testing.T) {
	r, proc := newFakeACPRunner(t)
	var convID string
	if _, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "hi", OnConversation: func(id string) { convID = id }}); err != nil {
		t.Fatal(err)
	}

	proc.Close() // the agent goes away, as after a crash or bot restart

	var reported string
	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "status", ConversationID: convID, OnConversation: func(id string) { reported = id }})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "session="+convID) {
		t.Errorf("expected the old session to be resumed, got %q", out)
	}
	if reported != "" {
		t.Errorf("resuming must not report a new conversation id, got %q", reported)
	}
}

func TestACPRunnerEditStreamsDiffAndThinking(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	var events []domain.ToolEvent
	var thinking string
	out, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt:          "edit please",
		VerboseThinking: true,
		OnThinking:      func(s string) { thinking = s },
		OnToolEvent:     func(e domain.ToolEvent) { events = append(events, e) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Changed the greeting." || thinking != "I should change the greeting." {
		t.Errorf("out=%q thinking=%q", out, thinking)
	}
	if len(events) != 1 || events[0].Kind != domain.ToolKindEdit || events[0].Target != "/w/main.go" || !strings.Contains(events[0].Detail, "halo") {
		t.Errorf("unexpected events %+v", events)
	}
}

func TestACPRunnerPermissionFlow(t *testing.T) {
	r, _ := newFakeACPRunner(t)

	var mu sync.Mutex
	var seen domain.PermissionRequest
	ask := func(answer string) func(context.Context, domain.PermissionRequest) string {
		return func(ctx context.Context, req domain.PermissionRequest) string {
			mu.Lock()
			seen = req
			mu.Unlock()
			if answer == "pick-allow" {
				for _, o := range req.Options {
					if o.Kind == "allow_once" {
						return o.ID
					}
				}
			}
			return answer
		}
	}

	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "ask", OnPermission: ask("pick-allow")})
	if err != nil {
		t.Fatal(err)
	}
	if out != "ran it (allow)" {
		t.Errorf("allow: got %q", out)
	}
	if seen.Command != "rm -rf build" || !seen.Risky {
		t.Errorf("request should carry the command and be flagged risky: %+v", seen)
	}
	for _, o := range seen.Options {
		if o.Kind == "allow_always" {
			t.Error("always-allow must not be offered for a risky command")
		}
	}

	out, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "ask", OnPermission: ask("")})
	if err != nil {
		t.Fatal(err)
	}
	if out != "skipped (selected)" {
		t.Errorf("deny: got %q (deny must pick the agent's reject option)", out)
	}

	out, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "ask", OnPermission: ask("always")})
	if err != nil {
		t.Fatal(err)
	}
	if out != "skipped (selected)" {
		t.Errorf("a hidden option must be refused, got %q", out)
	}
}

func TestACPRunnerPermissionTimeoutDenies(t *testing.T) {
	r, _ := newFakeACPRunner(t, WithPermissionTimeout(200*time.Millisecond))
	out, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt: "ask",
		OnPermission: func(ctx context.Context, req domain.PermissionRequest) string {
			<-ctx.Done() // nobody answers
			return ""
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "skipped (selected)" {
		t.Errorf("unanswered prompt should deny, got %q", out)
	}
}

func TestACPRunnerBlocksRiskyAutoApprovedCommand(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	start := time.Now()
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "risky-auto"})
	var blocked *domain.BlockedCommandError
	if !errors.As(err, &blocked) || blocked.Command != "rm -rf /tmp/x" {
		t.Fatalf("expected the risky command to be blocked, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("block took too long: %v", time.Since(start))
	}
	if r.IsRunning() {
		t.Error("runner should be idle")
	}
}

func TestACPRunnerCancel(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	go func() {
		for !r.IsRunning() {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		if !r.CancelCurrent() {
			t.Error("CancelCurrent should report a running turn")
		}
	}()
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "slow"})
	if !errors.Is(err, domain.ErrExecutionCancelled) {
		t.Fatalf("expected ErrExecutionCancelled, got %v", err)
	}
	if r.CancelCurrent() {
		t.Error("nothing should be running now")
	}
}

func TestACPRunnerTimeout(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	r.timeout = 300 * time.Millisecond
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "slow"})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
}

func TestACPRunnerModelsAndUsage(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	models, err := r.GetAvailableModels(context.Background())
	if err != nil || len(models) != 2 || models[1].ID != "fake-large" {
		t.Fatalf("models=%+v err=%v", models, err)
	}
	if _, err := r.GetUsage(context.Background()); err == nil {
		t.Error("usage without a fallback should say it is not available")
	}
}

func TestACPRunnerReportsStartFailure(t *testing.T) {
	proc := NewACPProcess(ACPAgent{Name: "missing", Title: "Missing", Command: "/nonexistent/agent"}, t.TempDir())
	r := NewACPRunner(proc, t.TempDir(), time.Minute)
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "could not start Missing") {
		t.Fatalf("unexpected error %v", err)
	}
	if r.IsRunning() {
		t.Error("runner should be idle")
	}
}

func TestToolCommandShapes(t *testing.T) {
	cases := map[string]string{
		`{"command":"ls -la"}`:                  "ls -la",
		`{"command":["bash","-lc","rm -rf x"]}`: "rm -rf x",
		`{"cmd":["git","status"]}`:              "git status",
	}
	for raw, want := range cases {
		got := toolCommand(acpToolCall(raw))
		if got != want {
			t.Errorf("%s: got %q want %q", raw, got, want)
		}
	}
}

func acpToolCall(raw string) acp.ToolCall {
	return acp.ToolCall{Kind: "execute", RawInput: []byte(raw)}
}
