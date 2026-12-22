package agent

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// These tests check the bridge's side of the contract with an ACP agent when the
// agent misbehaves: crashes, hangs, ignores cancel, sends noise, or several topics
// share one agent process. They use the scripted agent in acp/acptest, so they
// cover every ACP agent the bridge can start, including ones not installed here.

func TestACPAgentCrashMidTurnThenRecovers(t *testing.T) {
	r, proc := newFakeACPRunner(t)
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "crash"})
	if err == nil || !strings.Contains(err.Error(), "Fake Agent") {
		t.Fatalf("want an error naming the agent, got %v", err)
	}
	if r.IsRunning() {
		t.Fatal("runner must be idle after a crash")
	}

	var newID string
	out, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt:         "hello again",
		OnConversation: func(id string) { newID = id },
	})
	if err != nil || !strings.Contains(out, "hello again") {
		t.Fatalf("next turn should start the agent again: %q %v", out, err)
	}
	if newID == "" {
		t.Error("a new agent process means a new session, which the topic must store")
	}
	if c, _ := proc.Conn(context.Background()); c == nil || !c.Alive() {
		t.Error("agent should be running again")
	}
}

func TestACPAgentIgnoresCancelDoesNotLeak(t *testing.T) {
	old := cancelGrace
	cancelGrace = 300 * time.Millisecond
	defer func() { cancelGrace = old }()

	r, _ := newFakeACPRunner(t)
	// Warm up the agent so its reader goroutines are already counted.
	if _, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "warm"}); err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()

	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		start := time.Now()
		_, err := r.Execute(ctx, domain.PromptOptions{Prompt: "hang"})
		cancel()
		if !errors.Is(err, domain.ErrExecutionCancelled) {
			t.Fatalf("want ErrExecutionCancelled, got %v", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("cancel took %v", d)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines grew from %d to %d: abandoned prompt calls are leaking", before, after)
	}
}

func TestACPBlockedCommandThatKeepsRunningStopsAgent(t *testing.T) {
	oldGrace, oldWait := riskyGrace, blockStopWait
	riskyGrace, blockStopWait = 50*time.Millisecond, 300*time.Millisecond
	oldCancel := cancelGrace
	cancelGrace = 300 * time.Millisecond
	defer func() { riskyGrace, blockStopWait, cancelGrace = oldGrace, oldWait, oldCancel }()

	r, proc := newFakeACPRunner(t)
	first, err := proc.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "stuck-risky"})
	var blocked *domain.BlockedCommandError
	if !errors.As(err, &blocked) || blocked.Command != "rm -rf /tmp/y" {
		t.Fatalf("want the command blocked, got %v", err)
	}
	if first.Alive() {
		t.Fatal("the agent ignored cancel with the command still running; it must be stopped")
	}
	if out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "after"}); err != nil || !strings.Contains(out, "after") {
		t.Fatalf("agent should start again for the next turn: %q %v", out, err)
	}
}

func TestACPBlockedCommandThatStopsKeepsAgent(t *testing.T) {
	r, proc := newFakeACPRunner(t)
	first, _ := proc.Conn(context.Background())
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "risky-auto"})
	var blocked *domain.BlockedCommandError
	if !errors.As(err, &blocked) {
		t.Fatalf("want a block, got %v", err)
	}
	if !first.Alive() {
		t.Fatal("the agent stopped the command itself; it should not be restarted")
	}
}

func TestACPAgentNoiseIsIgnored(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	var deltas strings.Builder
	var mu sync.Mutex
	out, err := r.Execute(context.Background(), domain.PromptOptions{
		Prompt:      "garbage",
		OnTextDelta: func(s string) { mu.Lock(); deltas.WriteString(s); mu.Unlock() },
		OnToolEvent: func(domain.ToolEvent) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "LEAK") || strings.Contains(deltas.String(), "LEAK") {
		t.Fatal("updates for another session reached this topic")
	}
	if !strings.Contains(out, "survived") {
		t.Fatalf("got %q", out)
	}
}

func TestACPTopicsShareOneAgentWithoutCrossTalk(t *testing.T) {
	r1, proc := newFakeACPRunner(t)
	runners := []*ACPRunner{r1}
	for i := 0; i < 4; i++ {
		runners = append(runners, NewACPRunner(proc, t.TempDir(), time.Minute))
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(runners))
	for i, r := range runners {
		wg.Add(1)
		go func(i int, r *ACPRunner) {
			defer wg.Done()
			want := fmt.Sprintf("topic-%d-message", i)
			var streamed strings.Builder
			out, err := r.Execute(context.Background(), domain.PromptOptions{
				Prompt:      want,
				OnTextDelta: func(s string) { streamed.WriteString(s) },
			})
			if err != nil {
				errs <- err
				return
			}
			if !strings.Contains(out, want) || strings.Count(out, "topic-") != 1 || !strings.Contains(streamed.String(), want) {
				errs <- fmt.Errorf("topic %d got someone else's text: %q", i, out)
			}
		}(i, r)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestACPPermissionNobodyAnswersThenTurnCancelled(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	asked := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-asked; cancel() }()
	start := time.Now()
	out, err := r.Execute(ctx, domain.PromptOptions{
		Prompt: "ask",
		OnPermission: func(pctx context.Context, req domain.PermissionRequest) string {
			close(asked)
			<-pctx.Done() // the user never presses a button
			return ""
		},
	})
	// The agent may see the denial or the cancel first; either way nothing runs.
	if err != nil && !errors.Is(err, domain.ErrExecutionCancelled) {
		t.Fatalf("want a cancelled turn, got %v", err)
	}
	if err == nil && !strings.Contains(out, "skipped") {
		t.Fatalf("the command must not run: %q", out)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("open permission prompt kept the turn alive for %v", time.Since(start))
	}
}

func TestAgentEnvKeepsBridgeSecretsOut(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tg-secret")
	t.Setenv("TELEGRAM_PROXY", "socks5://x")
	t.Setenv("DEEPSEEK_API_KEY", "ds-secret")
	t.Setenv("AGENT_CODEX_ENV", "OPENAI_API_KEY=codex-secret")
	t.Setenv("HTTPS_PROXY", "http://proxy")
	env := strings.Join(agentEnv(ACPAgent{Name: "codex", Env: []string{"OWN=1"}}), "\n")
	for _, secret := range []string{"tg-secret", "socks5://x", "ds-secret", "codex-secret"} {
		if strings.Contains(env, secret) {
			t.Errorf("agent environment leaks %q", secret)
		}
	}
	if !strings.Contains(env, "OWN=1") || !strings.Contains(env, "HTTPS_PROXY=http://proxy") {
		t.Error("the agent's own settings and the proxy must stay")
	}
	if strings.Contains("\n"+strings.Join(agentEnv(ACPAgent{StripProxy: true}), "\n"), "\nHTTPS_PROXY=") {
		t.Error("StripProxy should remove the proxy")
	}
}

func TestAgentRouterOneTurnPerTopicAcrossAgents(t *testing.T) {
	made := map[string]*blockingRunner{}
	var mu sync.Mutex
	factory := func(name string) AgentFactory {
		return func() domain.AgentRunner {
			b := newBlockingRunner()
			mu.Lock()
			made[name] = b
			mu.Unlock()
			return slowStart{b}
		}
	}
	for round := 0; round < 20; round++ {
		r := NewAgentRouter(
			[]domain.AgentInfo{{Name: "claude"}, {Name: "codex"}},
			map[string]AgentFactory{"claude": factory("claude"), "codex": factory("codex")},
		)
		var started sync.WaitGroup
		results := make(chan error, 2)
		for _, a := range []string{"claude", "codex"} {
			started.Add(1)
			go func(a string) {
				started.Done()
				_, err := r.Execute(context.Background(), domain.PromptOptions{Agent: a, Prompt: "x"})
				results <- err
			}(a)
		}
		started.Wait()
		// One of the two must be refused while the other is running.
		var err error
		select {
		case err = <-results:
		case <-time.After(10 * time.Second):
			t.Fatalf("round %d: both turns are running in one topic", round)
		}
		if !errors.Is(err, domain.ErrAgentBusy) {
			t.Fatalf("round %d: two agents ran in one topic at once (first result %v)", round, err)
		}
		// Release the running turn. Its runner may not exist yet (the router
		// creates it on first use), so keep releasing until the turn returns.
		deadline := time.After(10 * time.Second)
	wait:
		for {
			mu.Lock()
			for _, b := range made {
				select {
				case <-b.release:
				default:
					close(b.release)
				}
			}
			mu.Unlock()
			select {
			case err := <-results:
				if err != nil {
					t.Fatalf("round %d: the running turn failed: %v", round, err)
				}
				break wait
			case <-deadline:
				t.Fatalf("round %d: the running turn never finished", round)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

// slowStart takes a moment before its turn shows as running, like an agent
// that is still starting its process or session.
type slowStart struct{ *blockingRunner }

func (s slowStart) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	time.Sleep(20 * time.Millisecond)
	return s.blockingRunner.Execute(ctx, opts)
}

func TestACPBridgeApprovesSafeRequestsInAuto(t *testing.T) {
	r, _ := newFakeACPRunner(t, WithBridgeApproval("auto"))
	asked := 0
	ask := func(context.Context, domain.PermissionRequest) string { asked++; return "" }

	// "safe-ask" asks to run "ls"; in auto the bridge answers without the user.
	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "safe-ask", Mode: "auto", OnPermission: ask})
	if err != nil || !strings.Contains(out, "ran it (allow)") || asked != 0 {
		t.Fatalf("safe command in auto should be approved by the bridge: out=%q err=%v asked=%d", out, err, asked)
	}

	// "ask" asks to run "rm -rf build": risky, so the user is asked even in auto.
	out, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "ask", Mode: "auto", OnPermission: ask})
	if err != nil || asked != 1 || !strings.Contains(out, "skipped") {
		t.Fatalf("risky command must go to the user: out=%q err=%v asked=%d", out, err, asked)
	}

	// Outside auto every request goes to the user.
	_, _ = r.Execute(context.Background(), domain.PromptOptions{Prompt: "safe-ask", Mode: "plan", OnPermission: ask})
	if asked != 2 {
		t.Fatalf("in plan the user must be asked, asked=%d", asked)
	}
}

func TestACPAgentNeedsLoginSaysSo(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	_, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "needs-login"})
	if err == nil || !strings.Contains(err.Error(), "not signed in on the server") {
		t.Fatalf("want a login hint, got %v", err)
	}
}

func TestPrintRunnersKeepTheBotTokenOut(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tg-secret")
	t.Setenv("DEEPSEEK_API_KEY", "ds-secret")
	for name, env := range map[string][]string{"agy -p": childEnv(true), "copilot -p": filterProxyEnv()} {
		joined := strings.Join(env, "\n")
		if strings.Contains(joined, "tg-secret") || strings.Contains(joined, "ds-secret") {
			t.Errorf("%s inherits the bot's secrets", name)
		}
	}
}

func TestACPBridgeAsksForFilesOutsideTheWorkspace(t *testing.T) {
	r, _ := newFakeACPRunner(t, WithBridgeApproval("auto"))
	var asked []domain.PermissionRequest
	ask := func(_ context.Context, req domain.PermissionRequest) string { asked = append(asked, req); return "" }

	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "read-file:WS/main.go", Mode: "auto", OnPermission: ask})
	if err != nil || !strings.Contains(out, "read: allow") || len(asked) != 0 {
		t.Fatalf("a file inside the workspace is the bridge's to allow: out=%q err=%v asked=%d", out, err, len(asked))
	}
	out, err = r.Execute(context.Background(), domain.PromptOptions{Prompt: "read-file:/home/someone/.ssh/id_ed25519", Mode: "auto", OnPermission: ask})
	if err != nil || len(asked) != 1 || !asked[0].Risky || !strings.Contains(out, "read: reject") {
		t.Fatalf("a file outside the workspace must go to the user: out=%q err=%v asked=%+v", out, err, asked)
	}
}

func TestCommandPathOutside(t *testing.T) {
	ws := "/home/u/project"
	outside := []string{"cat ~/.ssh/id_rsa", "cat $HOME/.aws/credentials", "cp .env /home/u/other/", "tar czf x.tgz ../secrets", "echo x > /etc/hosts", "grep -r key=/root/.netrc ."}
	inside := []string{"go test ./...", "cat /home/u/project/main.go", "ls -la", "/usr/bin/env python3 x.py", "echo hi > /tmp/out.txt", "make build 2>/dev/null", "git log --oneline"}
	for _, c := range outside {
		if commandPathOutside(c, ws) == "" {
			t.Errorf("%q reaches outside the workspace", c)
		}
	}
	for _, c := range inside {
		if p := commandPathOutside(c, ws); p != "" {
			t.Errorf("%q stays inside, flagged %q", c, p)
		}
	}
}

func TestACPModeComesBackAfterTheAgentChangesIt(t *testing.T) {
	r, _ := newFakeACPRunner(t)
	run := func(prompt string) string {
		out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: prompt, Mode: "plan", ConversationID: r.sessionIDForTest()})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := run("status"); !strings.Contains(out, "mode=plan") {
		t.Fatalf("plan should be applied: %q", out)
	}
	run("leave-plan")
	if out := run("status"); !strings.Contains(out, "mode=plan") {
		t.Fatalf("the topic is still in plan; it must be applied again after the agent left it: %q", out)
	}
}

// sessionIDForTest returns the topic's current session id.
func (r *ACPRunner) sessionIDForTest() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setup == nil {
		return ""
	}
	return r.setup.SessionID
}

func TestACPBridgeAsksWhenItCannotSeeTheCommand(t *testing.T) {
	r, _ := newFakeACPRunner(t, WithBridgeApproval("auto"))
	asked := 0
	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "blind-ask", Mode: "auto",
		OnPermission: func(context.Context, domain.PermissionRequest) string { asked++; return "" }})
	if err != nil || asked != 1 || !strings.Contains(out, "blind: reject") {
		t.Fatalf("a command the bridge cannot read must go to the user: out=%q err=%v asked=%d", out, err, asked)
	}
}
