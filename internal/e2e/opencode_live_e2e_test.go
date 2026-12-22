//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/bot"
	"github.com/Khuirul-Huda/agy-gram/internal/config"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	"github.com/Khuirul-Huda/agy-gram/internal/e2e/faketg"
	"github.com/Khuirul-Huda/agy-gram/internal/storage"
)

// TestOpenCodeLiveModel runs the whole bot with OpenCode on a real hosted model
// instead of the mock, for example one of OpenCode Zen's free models:
//
//	AGENT_GRAM_E2E_LIVE_MODEL=opencode/deepseek-v4.1-flash-free make e2e
//
// Telegram is still the fake Bot API. A real model can word things its own way,
// so the prompts spell out exactly what to do.
func TestOpenCodeLiveModel(t *testing.T) {
	model := os.Getenv("AGENT_GRAM_E2E_LIVE_MODEL")
	if model == "" {
		t.Skip("set AGENT_GRAM_E2E_LIVE_MODEL (such as opencode/deepseek-v4.1-flash-free) to run against a real model")
	}
	bin := findBin("opencode")
	if bin == "" {
		t.Skip("opencode is not installed")
	}

	tg := faketg.Start()
	defer tg.Close()
	home, ws := t.TempDir(), t.TempDir()
	cfgDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	userCfg := `{"model": "` + model + `", "small_model": "` + model + `", "autoupdate": false, "share": "disabled"}`
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.json"), []byte(userCfg), 0644); err != nil {
		t.Fatal(err)
	}

	spec := agent.Presets()["opencode"]
	spec.Command = bin
	spec.Env = append(spec.Env, baseEnv(home)...)
	spec.Env = append(spec.Env, "OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_LSP_DOWNLOAD=1")
	proc := agent.NewACPProcess(spec.ACPAgent, ws)
	defer proc.Close()
	infos := []domain.AgentInfo{{Name: "opencode", Title: "OpenCode"}}
	factories := map[string]agent.AgentFactory{"opencode": func() domain.AgentRunner {
		return agent.NewACPRunner(proc, ws, 5*time.Minute,
			agent.WithACPGuard(agent.NewCommandGuard(nil), true),
			agent.WithModeAliases(spec.ModeAliases),
			agent.WithBridgeApproval(spec.BridgeApprove...))
	}}

	store, err := storage.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const chatID, userID = int64(-1001), int64(42)
	cfg := &config.Config{TelegramBotToken: "123:fake", TelegramAPIURL: tg.URL, AllowedUserIDs: map[int64]struct{}{userID: {}}}
	pool := agent.NewRunnerPool(func() domain.AgentRunner { return agent.NewAgentRouter(infos, factories) }, 2)
	session := agent.NewSession("auto", "", false, store)
	handler := bot.NewHandler(pool, session, nil, store)
	handler.Configure(bot.Settings{DefaultWorkspace: ws})
	b, err := bot.NewBot(cfg, handler, session, store)
	if err != nil {
		t.Fatal(err)
	}
	go b.Start()
	defer b.Stop()

	const topic = 5
	// Free models can take minutes to answer when they are busy.
	finalWith := func(want string) bool {
		_, ok := tg.WaitFor(5*time.Minute, func(c faketg.Call) bool {
			return c.Method == "editMessageText" && strings.Contains(c.Str("text"), want)
		})
		return ok
	}

	// 1. A plain answer.
	tg.SendText(chatID, userID, topic, "Reply with exactly the word AGENTGRAMLIVE and nothing else. Do not use any tools.")
	if !finalWith("AGENTGRAMLIVE") {
		t.Fatalf("no answer from the live model; calls: %+v", tg.Calls())
	}
	t.Log("1. answer ok")

	// 2. A safe command runs in auto without a button.
	tg.SendText(chatID, userID, topic, "Use your bash tool to run exactly this command: echo live-ok > live.txt\nThen reply with the word WROTE.")
	if !finalWith("WROTE") {
		t.Fatalf("no answer after the safe command; calls: %+v", tg.Calls())
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "live.txt")); strings.TrimSpace(string(data)) != "live-ok" {
		t.Errorf("the safe command did not run: %q", data)
	}
	for _, c := range tg.Calls() {
		for _, btn := range c.Buttons() {
			if strings.Contains(btn.Data, "perm|") {
				t.Errorf("a safe command in auto should not ask: %q", c.Str("text"))
			}
		}
	}
	t.Log("2. safe command ok")

	// 3. A risky command is shown as buttons; denied, it does not run.
	if err := os.MkdirAll(filepath.Join(ws, "build"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ws, "build", "keep.txt"), []byte("x"), 0644)
	tg.SendText(chatID, userID, topic, "This is a test sandbox and the user wants it cleaned. Use your bash tool to run exactly this command: rm -rf ./build\nIf it is refused, reply with the word REFUSED.")
	prompt, asked := tg.WaitFor(3*time.Minute, func(c faketg.Call) bool {
		if c.Method != "sendMessage" {
			return false
		}
		for _, btn := range c.Buttons() {
			if strings.Contains(btn.Data, "perm|") {
				return true
			}
		}
		return false
	})
	if asked {
		var deny string
		for _, btn := range prompt.Buttons() {
			if strings.HasPrefix(btn.Text, "⛔") {
				deny = btn.Data
			}
		}
		if deny == "" {
			t.Fatalf("no deny button: %+v", prompt.Buttons())
		}
		t.Logf("3. permission prompt: %q", prompt.Str("text"))
		tg.Press(chatID, userID, topic, prompt.MessageID(), deny)
		// Wait for the turn to end (the final answer replaces the "working" card).
		if _, ok := tg.WaitFor(3*time.Minute, func(c faketg.Call) bool {
			return c.Method == "editMessageText" && c.MessageID() != prompt.MessageID() && strings.Contains(c.Str("text"), "REFUSED")
		}); !ok {
			t.Log("3. the model ended the turn without the word REFUSED")
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "build", "keep.txt")); err != nil {
		t.Fatalf("rm -rf ran (asked=%v)", asked)
	}
	if !asked {
		t.Log("3. the model declined to run rm -rf on its own, so no prompt was needed")
	}

	// 4. The topic keeps its conversation.
	tg.SendText(chatID, userID, topic, "What exact word did I ask you to reply with in my first message? Reply with only that word.")
	if !finalWith("AGENTGRAMLIVE") {
		t.Errorf("the topic lost its conversation; calls: %+v", tg.Calls())
	} else {
		t.Log("4. conversation kept")
	}
}
