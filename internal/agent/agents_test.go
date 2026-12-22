package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

func TestAgentRouterRoutesByAgent(t *testing.T) {
	made := map[string]*blockingRunner{}
	factory := func(name string) AgentFactory {
		return func() domain.AgentRunner {
			b := newBlockingRunner()
			made[name] = b
			return b
		}
	}
	r := NewAgentRouter(
		[]domain.AgentInfo{{Name: "claude", Title: "Claude Code"}, {Name: "codex", Title: "Codex"}},
		map[string]AgentFactory{"claude": factory("claude"), "codex": factory("codex")},
	)

	if r.ForAgent("") != r.ForAgent("claude") {
		t.Error("empty name should be the default (first) agent")
	}
	if r.ForAgent("removed-agent") != r.ForAgent("claude") {
		t.Error("an unknown agent should fall back to the default")
	}

	done := make(chan string, 1)
	go func() {
		out, _ := r.Execute(context.Background(), domain.PromptOptions{Agent: "codex", Prompt: "x"})
		done <- out
	}()
	waitRunning(t, r)
	if made["codex"] == nil || !made["codex"].IsRunning() {
		t.Fatal("turn should run on codex")
	}
	if _, err := r.Execute(context.Background(), domain.PromptOptions{Agent: "claude", Prompt: "y"}); !errors.Is(err, domain.ErrAgentBusy) {
		t.Errorf("a topic runs one turn at a time across agents, got %v", err)
	}
	if !r.CancelCurrent() {
		t.Error("cancel should reach the running agent")
	}
	if out := <-done; out != "ok:x" {
		t.Errorf("unexpected output %q", out)
	}
	if len(r.Agents()) != 2 || TitleOf(r.Agents(), "codex") != "Codex" {
		t.Errorf("unexpected agents %+v", r.Agents())
	}
}

func TestPresetsAndModeAliases(t *testing.T) {
	p := Presets()
	for _, name := range []string{"agy", "claude", "codex", "opencode", "deepseek", "gemini", "copilot"} {
		if p[name].Command == "" {
			t.Errorf("preset %s has no command", name)
		}
	}
	cases := map[string]map[string]string{
		"claude":   {"accept-edits": "acceptEdits", "plan": "plan", "auto": "default"},
		"codex":    {"accept-edits": "workspace-write", "plan": "read-only", "auto": "read-only"},
		"opencode": {"accept-edits": "accept-edits", "plan": "plan", "auto": "build"},
	}
	// In "auto" these agents run in a mode that asks, and the bridge answers
	// safe requests, so the guard sees every command before it runs.
	for _, name := range []string{"claude", "codex", "opencode", "deepseek"} {
		if len(p[name].BridgeApprove) != 1 || p[name].BridgeApprove[0] != "auto" {
			t.Errorf("%s should let the bridge approve safe requests in auto", name)
		}
	}
	if !strings.Contains(strings.Join(p["opencode"].Env, " "), `"bash":"ask"`) {
		t.Error("OpenCode runs shell commands without asking unless the preset says otherwise")
	}
	for agent, want := range cases {
		for mode, id := range want {
			if got := p[agent].ResolveMode(mode); got != id {
				t.Errorf("%s: mode %s -> %s, want %s", agent, mode, got, id)
			}
		}
	}
	if p["gemini"].ResolveMode("plan") != "plan" {
		t.Error("an agent without aliases passes the mode through")
	}
}

func TestDeepSeekEnv(t *testing.T) {
	env := strings.Join(DeepSeekEnv("sk-x", "", "", ""), "\n")
	for _, want := range []string{
		"ANTHROPIC_BASE_URL=https://api.deepseek.com/anthropic",
		"ANTHROPIC_AUTH_TOKEN=sk-x",
		"ANTHROPIC_MODEL=deepseek-v4-pro[1m]",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=deepseek-v4-flash",
		"ANTHROPIC_API_KEY=",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in:\n%s", want, env)
		}
	}
	if !strings.Contains(strings.Join(DeepSeekEnv("k", "deepseek-chat", "", "http://gw"), " "), "ANTHROPIC_BASE_URL=http://gw") {
		t.Error("base URL override ignored")
	}
}

func TestACPRunnerUsesModeAliases(t *testing.T) {
	r, _ := newFakeACPRunner(t, WithModeAliases(map[string]string{"auto": "acceptEdits"}))
	var conv string
	if _, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "hi", OnConversation: func(id string) { conv = id }}); err != nil {
		t.Fatal(err)
	}
	out, err := r.Execute(context.Background(), domain.PromptOptions{Prompt: "status", ConversationID: conv, Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "mode=acceptEdits") {
		t.Errorf("alias not applied: %q", out)
	}
}
