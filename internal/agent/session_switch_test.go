package agent

import (
	"path/filepath"
	"sync"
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

func TestForTopicReturnsOneInstanceUnderRace(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for round := 0; round < 50; round++ {
		main := NewSession("auto", "", false, store)
		got := make(chan interface{}, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); got <- main.ForTopic(-1, 7) }()
		}
		wg.Wait()
		close(got)
		first := <-got
		for s := range got {
			if s != first {
				t.Fatalf("round %d: two instances for one topic; settings saved on one are lost on the other", round)
			}
		}
	}
}
