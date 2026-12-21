package bot

import (
	"context"
	"fmt"
	"html"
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
		return ""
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

func formatPermissionRequest(req domain.PermissionRequest, lang string) string {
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
		sb.WriteString("\n" + html.EscapeString(truncateRunes(req.Title, 200, "…")))
	}
	if req.Command != "" {
		sb.WriteString(fmt.Sprintf("\n<pre><code class=\"language-bash\">%s</code></pre>", html.EscapeString(truncateRunes(req.Command, 1500, "\n…"))))
	}
	for _, p := range req.Paths {
		sb.WriteString(fmt.Sprintf("\n📄 <code>%s</code>", html.EscapeString(p)))
	}
	if req.Diff != "" {
		sb.WriteString(fmt.Sprintf("\n<pre><code class=\"language-diff\">%s</code></pre>", html.EscapeString(truncateRunes(req.Diff, 1500, "\n…"))))
	}
	if req.Reason != "" {
		sb.WriteString("\n<i>" + html.EscapeString(truncateRunes(req.Reason, 300, "…")) + "</i>")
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
