package agent

import (
	"path/filepath"
	"testing"

	"github.com/Khuirul-Huda/agy-gram/internal/storage"
)

func TestSwitchSessionRestoresItsAgent(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	main := NewSession("auto", "", false, store)

	topic := main.ForTopic(-1, 3)
	topic.SetAgent("claude")
	topic.SetConversationID("claude-conv")

	other := main.ForTopic(-1, 4)
	other.SetAgent("opencode")
	if err := other.SwitchSession("claude-conv"); err != nil {
		t.Fatal(err)
	}
	if other.GetConversationID() != "claude-conv" || other.GetAgent() != "claude" {
		t.Fatalf("switching to a Claude Code conversation must switch the agent too: conv=%q agent=%q",
			other.GetConversationID(), other.GetAgent())
	}
}
