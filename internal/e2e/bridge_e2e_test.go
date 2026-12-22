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
	"github.com/Khuirul-Huda/agy-gram/internal/e2e/mockllm"
	"github.com/Khuirul-Huda/agy-gram/internal/storage"
)

// TestBridgeEndToEnd runs the whole bot: a fake Telegram Bot API feeds it forum
// topic messages, the bot routes them to real Claude Code and OpenCode processes
// (talking to the mock model), permission prompts come back as buttons that the
// test presses, and the answers are edited into the topic.
func TestBridgeEndToEnd(t *testing.T) {
	claudeBin, opencodeBin := findBin("claude-agent-acp"), findBin("opencode")
	if claudeBin == "" || opencodeBin == "" {
		t.Skip("needs claude-agent-acp and opencode")
	}

	mock := mockllm.Start()
	defer mock.Close()
	tg := faketg.Start()
	defer tg.Close()

	home, ws := t.TempDir(), t.TempDir()
	envFor := func(name string) []string {
		for _, c := range cases {
			if c.name == name {
				return append(baseEnv(home), c.setup(t, mock.URL, home, ws)...)
			}
		}
		t.Fatalf("no case %s", name)
		return nil
	}

	const chatID, userID, stranger = int64(-1001), int64(42), int64(99)
	cfg := &config.Config{
		TelegramBotToken: "123:fake",
		TelegramAPIURL:   tg.URL,
		AllowedUserIDs:   map[int64]struct{}{userID: {}},
	}

	store, err := storage.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	guard := agent.NewCommandGuard(nil)
	agents := []string{"claude", "opencode"}
	var infos []domain.AgentInfo
	factories := map[string]agent.AgentFactory{}
	for _, name := range agents {
		spec := agent.Presets()[name]
		spec.Command = findBin(spec.Command)
		spec.Env = append(spec.Env, envFor(name)...)
		proc := agent.NewACPProcess(spec.ACPAgent, ws)
		defer proc.Close()
		infos = append(infos, domain.AgentInfo{Name: spec.Name, Title: spec.Title})
		s := spec
		factories[name] = func() domain.AgentRunner {
			return agent.NewACPRunner(proc, ws, 3*time.Minute,
				agent.WithACPGuard(guard, true),
				agent.WithModeAliases(s.ModeAliases),
				agent.WithBridgeApproval(s.BridgeApprove...))
		}
	}
	pool := agent.NewRunnerPool(func() domain.AgentRunner { return agent.NewAgentRouter(infos, factories) }, 2)
	// "auto", the bot's default mode.
	session := agent.NewSession("auto", "", false, store)
	handler := bot.NewHandler(pool, session, nil, store)
	handler.Configure(bot.Settings{DefaultWorkspace: ws})

	b, err := bot.NewBot(cfg, handler, session, store)
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	go b.Start()
	defer b.Stop()

	inThread := func(thread string) func(faketg.Call) bool {
		return func(c faketg.Call) bool { return c.Str("message_thread_id") == thread }
	}

	// 1. Topic 7 switches to OpenCode.
	tg.SendText(chatID, userID, 7, "/agent opencode")
	if _, ok := tg.WaitFor(10*time.Second, func(c faketg.Call) bool {
		return c.Method == "sendMessage" && inThread("7")(c) && strings.Contains(c.Str("text"), "OpenCode")
	}); !ok {
		t.Fatalf("no agent switch confirmation in topic 7; calls: %+v", tg.Calls())
	}

	// 2. Topic 9 (default agent, Claude Code, auto mode): a safe command runs
	//    without any button.
	tg.SendText(chatID, userID, 9, "E2E-RUN:echo bridge-ok > bridge.txt && cat bridge.txt")
	if _, ok := tg.WaitFor(60*time.Second, func(c faketg.Call) bool {
		return c.Method == "editMessageText" && strings.Contains(c.Str("text"), "E2E-DONE bridge-ok")
	}); !ok {
		t.Fatalf("no final answer for topic 9; calls: %+v\nmock: %v", tg.Calls(), mock.Requests())
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "bridge.txt")); strings.TrimSpace(string(data)) != "bridge-ok" {
		t.Errorf("the safe command did not run: %q", data)
	}
	for _, c := range tg.Calls() {
		for _, btn := range c.Buttons() {
			if strings.Contains(btn.Data, "perm|") {
				t.Errorf("a safe command in auto should not show permission buttons: %+v", c)
			}
		}
	}

	for _, c := range tg.Calls() {
		if c.Method == "sendChatAction" && c.Str("message_thread_id") == "" {
			t.Errorf("typing shown outside the topic: %+v", c.Params)
		}
	}

	// 3. A risky command in topic 9 comes back as buttons; the user denies it.
	_ = os.MkdirAll(filepath.Join(ws, "build"), 0755)
	_ = os.WriteFile(filepath.Join(ws, "build", "keep.txt"), []byte("x"), 0644)
	tg.SendText(chatID, userID, 9, "E2E-RUN:rm -rf ./build")
	prompt, ok := tg.WaitFor(60*time.Second, func(c faketg.Call) bool {
		if c.Method != "sendMessage" || !inThread("9")(c) {
			return false
		}
		for _, btn := range c.Buttons() {
			if strings.Contains(btn.Data, "perm|") {
				return true
			}
		}
		return false
	})
	if !ok {
		t.Fatalf("no permission prompt in topic 9; calls: %+v\nmock: %v", tg.Calls(), mock.Requests())
	}
	if !strings.Contains(prompt.Str("text"), "rm -rf ./build") || !strings.Contains(strings.ToLower(prompt.Str("text")), "risky") && !strings.Contains(strings.ToLower(prompt.Str("text")), "berisiko") {
		t.Errorf("prompt should show the command and flag it: %q", prompt.Str("text"))
	}
	var deny string
	for _, btn := range prompt.Buttons() {
		if strings.HasPrefix(btn.Text, "♾️") {
			t.Errorf("no always-allow for a risky command: %+v", prompt.Buttons())
		}
		if strings.HasPrefix(btn.Text, "⛔") {
			deny = btn.Data
		}
	}
	if deny == "" {
		t.Fatalf("no deny button: %+v", prompt.Buttons())
	}
	tg.Press(chatID, userID, 9, prompt.MessageID(), deny)
	if _, ok := tg.WaitFor(60*time.Second, func(c faketg.Call) bool {
		return c.Method == "editMessageText" && c.MessageID() == prompt.MessageID()
	}); !ok {
		t.Fatalf("the prompt was not updated after the press; calls: %+v", tg.Calls())
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(filepath.Join(ws, "build", "keep.txt")); err != nil {
		t.Fatal("the denied rm -rf ran")
	}

	// 4. Topic 7 now talks to OpenCode (OpenAI-style requests reach the mock).
	tg.SendText(chatID, userID, 7, "say hello")
	if _, ok := tg.WaitFor(60*time.Second, func(c faketg.Call) bool {
		return c.Method == "editMessageText" && strings.Contains(c.Str("text"), "E2E-HELLO")
	}); !ok {
		t.Fatalf("no answer from OpenCode in topic 7; calls: %+v", tg.Calls())
	}
	usedChat := false
	for _, l := range mock.Requests() {
		usedChat = usedChat || strings.Contains(l, "/chat/completions")
	}
	if !usedChat {
		t.Errorf("topic 7 should have used OpenCode (chat completions): %v", mock.Requests())
	}

	// 5. A stranger gets no answer at all.
	before := len(tg.Calls())
	tg.SendText(chatID, stranger, 0, "hello?")
	time.Sleep(1500 * time.Millisecond)
	for _, c := range tg.Calls()[before:] {
		if c.Method == "sendMessage" {
			t.Errorf("the bot answered a stranger: %+v", c)
		}
	}
}
