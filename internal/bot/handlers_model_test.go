package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

type mockRunner struct {
	models    []domain.ModelInfo
	refreshFn func(ctx context.Context) ([]domain.ModelInfo, error)
}

func (m *mockRunner) Execute(ctx context.Context, opts domain.PromptOptions) (string, error) {
	return "", nil
}

func (m *mockRunner) GetUsage(ctx context.Context) (*domain.QuotaInfo, error) {
	return nil, nil
}

func (m *mockRunner) GetAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	return m.models, nil
}

func (m *mockRunner) RefreshAvailableModels(ctx context.Context) ([]domain.ModelInfo, error) {
	if m.refreshFn != nil {
		return m.refreshFn(ctx)
	}
	return m.models, nil
}

func (m *mockRunner) CancelCurrent() bool { return false }
func (m *mockRunner) IsRunning() bool     { return false }

type mockSession struct {
	model  string
	effort string
}

func (s *mockSession) ShouldContinue() bool                  { return false }
func (s *mockSession) SetContinue(bool)                      {}
func (s *mockSession) GetConversationID() string             { return "" }
func (s *mockSession) SetConversationID(string)              {}
func (s *mockSession) GetWorkspace() string                  { return "" }
func (s *mockSession) SetWorkspace(string)                   {}
func (s *mockSession) GetLastUserID() int64                  { return 0 }
func (s *mockSession) SetLastUserID(int64)                   {}
func (s *mockSession) GetMode() string                       { return "auto" }
func (s *mockSession) SetMode(string)                        {}
func (s *mockSession) GetModel() string                      { return s.model }
func (s *mockSession) SetModel(m string)                     { s.model = m }
func (s *mockSession) GetEffort() string                     { return s.effort }
func (s *mockSession) SetEffort(e string)                    { s.effort = e }
func (s *mockSession) GetLanguage() string                   { return "id" }
func (s *mockSession) SetLanguage(string)                    {}
func (s *mockSession) IsThinkingEnabled() bool               { return false }
func (s *mockSession) SetThinkingEnabled(bool)               {}
func (s *mockSession) GetLastDeliveredStepIndex() int        { return 0 }
func (s *mockSession) SetLastDeliveredStepIndex(int)         {}
func (s *mockSession) Reset()                                {}
func (s *mockSession) ListSessions(int) ([]domain.SessionRecord, error) {
	return nil, nil
}
func (s *mockSession) SwitchSession(string) error            { return nil }
func (s *mockSession) ForTopic(int64, int) domain.SessionManager {
	return s
}

func TestBuildModelMenu_DynamicModels(t *testing.T) {
	runner := &mockRunner{
		models: []domain.ModelInfo{
			{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
			{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6"},
		},
	}
	sess := &mockSession{
		model:  "gemini-4-hydrogen-high",
		effort: "high",
	}

	h := &Handler{
		runner:  runner,
		session: sess,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	text, menu := h.buildModelMenu(ctx)

	if !strings.Contains(text, "gemini-4-hydrogen-high") {
		t.Errorf("expected text to contain active model, got: %s", text)
	}
	if !strings.Contains(text, "high") {
		t.Errorf("expected text to contain active effort, got: %s", text)
	}

	if menu == nil || len(menu.InlineKeyboard) == 0 {
		t.Fatalf("expected non-empty menu keyboard")
	}

	// Verify button labels: first button should be active and have checkmark
	firstRow := menu.InlineKeyboard[0]
	if len(firstRow) != 2 {
		t.Fatalf("expected 2 buttons in first row, got %d", len(firstRow))
	}
	if !strings.HasPrefix(firstRow[0].Text, "✅") {
		t.Errorf("expected active model button to have checkmark prefix, got: %s", firstRow[0].Text)
	}
	if strings.HasPrefix(firstRow[1].Text, "✅") {
		t.Errorf("expected inactive model button to NOT have checkmark prefix, got: %s", firstRow[1].Text)
	}
}

func TestBuildModelMenu_FallbackOnRunnerError(t *testing.T) {
	runner := &mockRunner{
		models: nil, // empty / error simulation
	}
	sess := &mockSession{}

	h := &Handler{
		runner:  runner,
		session: sess,
	}

	ctx := context.Background()
	text, menu := h.buildModelMenu(ctx)

	if !strings.Contains(text, "Pengaturan Model") {
		t.Errorf("unexpected menu text: %s", text)
	}

	if menu == nil || len(menu.InlineKeyboard) == 0 {
		t.Fatalf("expected fallback buttons when runner returns empty")
	}
}
