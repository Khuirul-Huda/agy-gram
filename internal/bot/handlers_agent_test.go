package bot

import (
	"context"
	"strings"
	"testing"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

type stubRunner struct {
	name    string
	running bool
}

func (s *stubRunner) Execute(ctx context.Context, o domain.PromptOptions) (string, error) {
	return s.name, nil
}
func (s *stubRunner) GetUsage(context.Context) (*domain.QuotaInfo, error) { return nil, nil }
func (s *stubRunner) GetAvailableModels(context.Context) ([]domain.ModelInfo, error) {
	return []domain.ModelInfo{{ID: s.name + "-model", Name: s.name + " model"}}, nil
}
func (s *stubRunner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return s.GetAvailableModels(ctx)
}
func (s *stubRunner) CancelCurrent() bool { return false }
func (s *stubRunner) IsRunning() bool     { return s.running }

func newAgentHandler() (*Handler, *agent.Session) {
	infos := []domain.AgentInfo{{Name: "claude", Title: "Claude Code"}, {Name: "opencode", Title: "OpenCode"}}
	factories := map[string]agent.AgentFactory{
		"claude":   func() domain.AgentRunner { return &stubRunner{name: "claude"} },
		"opencode": func() domain.AgentRunner { return &stubRunner{name: "opencode"} },
	}
	pool := agent.NewRunnerPool(func() domain.AgentRunner { return agent.NewAgentRouter(infos, factories) }, 2)
	sess := agent.NewSession("auto", "", false)
	return NewHandler(pool, sess, nil), sess
}

func TestAgentSwitchPerTopic(t *testing.T) {
	h, sess := newAgentHandler()
	b := offlineBot(t)
	chat := &tele.Chat{ID: -100}
	topicA := b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 1, TopicMessage: true, Chat: chat}})
	topicB := b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 2, TopicMessage: true, Chat: chat}})

	if h.agentName(topicA) != "claude" {
		t.Fatalf("default agent should be claude, got %q", h.agentName(topicA))
	}

	sessA := sess.ForTopic(-100, 1)
	sessA.SetConversationID("conv-claude")
	if err := h.switchAgent(topicA, "opencode"); err != nil {
		t.Fatal(err)
	}
	if h.agentName(topicA) != "opencode" || h.agentName(topicB) != "claude" {
		t.Errorf("agent choice must be per topic: A=%s B=%s", h.agentName(topicA), h.agentName(topicB))
	}
	if sessA.GetConversationID() != "" {
		t.Error("switching agent must start a new conversation")
	}
	if out, _ := h.agentRunner(topicA).Execute(context.Background(), domain.PromptOptions{Prompt: "x"}); out != "opencode" {
		t.Errorf("topic A should run on opencode, got %q", out)
	}
	if err := h.switchAgent(topicA, "nope"); err == nil || !strings.Contains(err.Error(), "claude, opencode") {
		t.Errorf("unknown agent should list the configured ones, got %v", err)
	}

	text, menu := h.buildAgentMenu(topicA)
	if !strings.Contains(text, "OpenCode") || menu == nil {
		t.Errorf("menu should show the active agent: %s", text)
	}
	modelsText, modelsMenu := h.buildModelMenuFor(context.Background(), topicA)
	if !strings.Contains(modelsMenu.InlineKeyboard[0][0].Text, "opencode model") {
		t.Errorf("model menu should list the topic agent's models: %s %+v", modelsText, modelsMenu.InlineKeyboard[0])
	}
}
