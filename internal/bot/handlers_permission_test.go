package bot

import (
	"strings"
	"testing"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

func offlineBot(t *testing.T) *tele.Bot {
	t.Helper()
	b, err := tele.NewBot(tele.Settings{Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPermissionCallbackDeliversChoice(t *testing.T) {
	h := &Handler{}
	p := &pendingPermission{answer: make(chan string, 1), options: []domain.PermissionOption{
		{ID: "a", Name: "Allow", Kind: "allow_once"},
		{ID: "r", Name: "Reject", Kind: "reject_once"},
	}}
	h.permissions.Store("k1", p)

	b := offlineBot(t)
	press := func(data string) {
		c := b.NewContext(tele.Update{Callback: &tele.Callback{ID: "1", Data: data}})
		_ = h.HandlePermissionCallback(c)
	}

	press("k1|9")   // unknown option: ignored
	press("nope|0") // unknown request: ignored
	press("k1|1")   // reject
	press("k1|0")   // second press must not override the first
	select {
	case got := <-p.answer:
		if got != "r" {
			t.Errorf("expected the first valid press (r), got %q", got)
		}
	default:
		t.Fatal("expected a choice to be delivered")
	}
	select {
	case extra := <-p.answer:
		t.Errorf("only one answer may be delivered, got extra %q", extra)
	default:
	}
}

func TestFormatPermissionRequest(t *testing.T) {
	text := formatPermissionRequest(domain.PermissionRequest{
		Agent: "Claude Code", Title: "Run tests", Command: "rm -rf <build>", Risky: true, RiskReason: "rm with recursive or force flags",
		Paths: []string{"/w/a.go"},
	}, "en")
	for _, want := range []string{"Claude Code asks for permission", "rm -rf &lt;build&gt;", "/w/a.go", "Risky command"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if !strings.HasPrefix(permissionLabel(domain.PermissionOption{Name: "Allow", Kind: "allow_once"}, "en"), "✅") {
		t.Error("allow option should get a check mark")
	}
}

func TestTopicThread(t *testing.T) {
	b := offlineBot(t)
	inTopic := b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 42, TopicMessage: true, Chat: &tele.Chat{ID: 1}}})
	if topicThread(inTopic) != 42 {
		t.Error("topic message should report its thread")
	}
	replyChain := b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 42, Chat: &tele.Chat{ID: 1}}})
	if topicThread(replyChain) != 0 {
		t.Error("a reply chain in an ordinary group is not a forum topic")
	}
	opts := withThread(42, tele.ModeHTML)
	if so, ok := opts[0].(*tele.SendOptions); !ok || so.ThreadID != 42 || opts[1] != tele.ModeHTML {
		t.Errorf("unexpected options %#v", opts)
	}
	if len(withThread(0, tele.ModeHTML)) != 1 {
		t.Error("no thread means no extra option")
	}
}

func TestFormatPermissionRequestFitsOneMessage(t *testing.T) {
	var paths []string
	for i := 0; i < 40; i++ {
		paths = append(paths, "/srv/app/"+strings.Repeat("<dir>", 20)+"/file.go")
	}
	req := domain.PermissionRequest{
		Agent:   "Codex",
		Title:   strings.Repeat("<&>", 200),
		Command: strings.Repeat("echo '<x>' && ", 300),
		Diff:    strings.Repeat("+<b>&amp;</b>\n", 400),
		Reason:  strings.Repeat("<", 400),
		Paths:   paths,
	}
	for _, lang := range []string{"en", "id"} {
		text := formatPermissionRequest(req, lang)
		if n := len([]rune(text)); n > permissionTextLimit {
			t.Fatalf("%s prompt is %d characters, over the limit", lang, n)
		}
		if !strings.Contains(text, "echo") {
			t.Fatalf("the command must stay visible:\n%s", text)
		}
		if !strings.Contains(text, "+35") {
			t.Fatalf("extra paths should be counted, not listed:\n%s", text)
		}
	}
}
