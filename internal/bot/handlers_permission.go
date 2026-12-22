package bot

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

// pendingPermission is a permission prompt waiting for a button press.
type pendingPermission struct {
	answer  chan string
	options []domain.PermissionOption
	once    sync.Once
}

var permissionSeq atomic.Uint64

// askPermission shows an agent's permission request with one button per option
// and blocks until a button is pressed or ctx ends (which denies).
func (h *Handler) askPermission(ctx context.Context, c tele.Context, lang string, req domain.PermissionRequest) string {
	if len(req.Options) == 0 {
		return ""
	}
	key := strconv.FormatUint(permissionSeq.Add(1), 36)
	p := &pendingPermission{answer: make(chan string, 1), options: req.Options}
	h.permissions.Store(key, p)
	defer h.permissions.Delete(key)

	menu := &tele.ReplyMarkup{}
	var rows []tele.Row
	for i, o := range req.Options {
		rows = append(rows, menu.Row(menu.Data(permissionLabel(o, lang), "perm", key+"|"+strconv.Itoa(i))))
	}
	menu.Inline(rows...)

	text := formatPermissionRequest(req, lang)
	msg, err := c.Bot().Send(c.Recipient(), text, withThread(topicThread(c), menu, tele.ModeHTML)...)
	if err != nil {
		// Without the prompt nobody can answer, and the agent would be denied
		// in silence: try a short plain version, and log why.
		slog.Warn("Could not send permission prompt, trying a short one", "error", err)
		text = html.EscapeString(truncateRunes(plainPermissionSummary(req), 500, "…"))
		msg, err = c.Bot().Send(c.Recipient(), text, withThread(topicThread(c), menu, tele.ModeHTML)...)
		if err != nil {
			slog.Error("Could not send permission prompt; the request is denied", "error", err)
			return ""
		}
	}

	var chosen string
	select {
	case chosen = <-p.answer:
	case <-ctx.Done():
	}

	outcome := msgPermissionDenied(lang)
	for _, o := range req.Options {
		if o.ID == chosen {
			outcome = msgPermissionChosen(lang, o.Name)
		}
	}
	if chosen == "" && ctx.Err() != nil {
		outcome = msgPermissionTimedOut(lang)
	}
	_, _ = safeEditMessage(c.Bot(), msg, text+"\n\n"+outcome, tele.ModeHTML)
	return chosen
}

// HandlePermissionCallback receives a permission button press.
func (h *Handler) HandlePermissionCallback(c tele.Context) error {
	cb := c.Callback()
	if cb == nil {
		return nil
	}
	key, idxStr, ok := strings.Cut(cb.Data, "|")
	idx, err := strconv.Atoi(idxStr)
	val, found := h.permissions.Load(key)
	if !ok || err != nil || !found {
		return c.Respond(&tele.CallbackResponse{Text: "This request has expired."})
	}
	p := val.(*pendingPermission)
	if idx < 0 || idx >= len(p.options) {
		return c.Respond(&tele.CallbackResponse{Text: "Unknown option."})
	}
	p.once.Do(func() { p.answer <- p.options[idx].ID })
	return c.Respond(&tele.CallbackResponse{Text: p.options[idx].Name})
}

func permissionLabel(o domain.PermissionOption, lang string) string {
	icon := "❔"
	switch o.Kind {
	case "allow_once":
		icon = "✅"
	case "allow_always":
		icon = "♾️"
	case "reject_once", "reject_always":
		icon = "⛔"
	}
	name := o.Name
	if name == "" {
		name = o.Kind
	}
	return icon + " " + truncateRunes(name, 40, "…")
}

// permissionTextLimit keeps a prompt under Telegram's 4096-character limit,
// with room for the outcome line added when it is answered.
const permissionTextLimit = 3800

// maxPermissionPaths is how many paths a prompt lists before "and N more".
const maxPermissionPaths = 5

// formatPermissionRequest renders a request, shrinking the command and diff
// until the HTML fits in one message (escaping can make text much longer).
func formatPermissionRequest(req domain.PermissionRequest, lang string) string {
	var text string
	for _, limit := range []int{1500, 600, 200, 0} {
		text = formatPermissionRequestWith(req, lang, limit)
		if len([]rune(text)) <= permissionTextLimit {
			return text
		}
	}
	return html.EscapeString(truncateRunes(plainPermissionSummary(req), 500, "…"))
}

func plainPermissionSummary(req domain.PermissionRequest) string {
	agent := req.Agent
	if agent == "" {
		agent = "Agent"
	}
	what := req.Command
	if what == "" {
		what = req.Title
	}
	return "🔐 " + agent + " asks for permission: " + what
}

func formatPermissionRequestWith(req domain.PermissionRequest, lang string, limit int) string {
	textMax := 300 // title, reason and each path
	if limit < 600 {
		textMax = 100
	}
	var sb strings.Builder
	agent := req.Agent
	if agent == "" {
		agent = "Agent"
	}
	if lang == "en" {
		sb.WriteString(fmt.Sprintf("🔐 <b>%s asks for permission</b>", html.EscapeString(agent)))
	} else {
		sb.WriteString(fmt.Sprintf("🔐 <b>%s minta izin</b>", html.EscapeString(agent)))
	}
	if req.Title != "" && req.Title != req.Command {
		sb.WriteString("\n" + html.EscapeString(truncateRunes(req.Title, textMax, "…")))
	}
	if req.Command != "" {
		cmdLimit := limit
		if cmdLimit < 200 {
			cmdLimit = 200 // the command is what the user decides on; keep some of it
		}
		sb.WriteString(fmt.Sprintf("\n<pre><code class=\"language-bash\">%s</code></pre>", html.EscapeString(truncateRunes(req.Command, cmdLimit, "\n…"))))
	}
	for i, p := range req.Paths {
		if i == maxPermissionPaths {
			sb.WriteString(fmt.Sprintf("\n📄 … +%d", len(req.Paths)-maxPermissionPaths))
			break
		}
		sb.WriteString(fmt.Sprintf("\n📄 <code>%s</code>", html.EscapeString(truncateRunes(p, textMax, "…"))))
	}
	if req.Diff != "" && limit > 0 {
		sb.WriteString(fmt.Sprintf("\n<pre><code class=\"language-diff\">%s</code></pre>", html.EscapeString(truncateRunes(req.Diff, limit, "\n…"))))
	}
	if req.Reason != "" {
		sb.WriteString("\n<i>" + html.EscapeString(truncateRunes(req.Reason, textMax, "…")) + "</i>")
	}
	if req.Risky {
		if lang == "en" {
			sb.WriteString(fmt.Sprintf("\n\n⚠️ <b>Risky command</b> (%s). Only \"allow once\" is offered.", html.EscapeString(req.RiskReason)))
		} else {
			sb.WriteString(fmt.Sprintf("\n\n⚠️ <b>Perintah berisiko</b> (%s). Hanya \"izinkan sekali\" yang tersedia.", html.EscapeString(req.RiskReason)))
		}
	}
	return sb.String()
}
