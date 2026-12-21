package bot

import (
	"fmt"
	"html"
	"strings"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

// agents lists the agents a topic can use, default first.
func (h *Handler) agents(c tele.Context) []domain.AgentInfo {
	if r, ok := h.runnerFor(c).(domain.AgentRouter); ok {
		if agents := r.Agents(); len(agents) > 0 {
			return agents
		}
	}
	return []domain.AgentInfo{{Name: "agy", Title: "Antigravity"}}
}

// agentName returns the agent the topic of c uses (the default when unset or unknown).
func (h *Handler) agentName(c tele.Context) string {
	agents := h.agents(c)
	want := h.getSession(c).GetAgent()
	for _, a := range agents {
		if a.Name == want {
			return a.Name
		}
	}
	if len(agents) > 0 {
		return agents[0].Name
	}
	return ""
}

func (h *Handler) agentTitle(c tele.Context) string {
	name := h.agentName(c)
	for _, a := range h.agents(c) {
		if a.Name == name {
			return a.Title
		}
	}
	return name
}

// agentRunner returns the runner of the agent the topic of c uses.
func (h *Handler) agentRunner(c tele.Context) domain.AgentRunner {
	run := h.runnerFor(c)
	if r, ok := run.(domain.AgentRouter); ok && len(r.Agents()) > 0 {
		if ar := r.ForAgent(h.agentName(c)); ar != nil {
			return ar
		}
	}
	return run
}

// HandleAgent shows the agent picker, or switches with /agent <name>.
func (h *Handler) HandleAgent(c tele.Context) error {
	if name := strings.ToLower(strings.TrimSpace(c.Message().Payload)); name != "" {
		if err := h.switchAgent(c, name); err != nil {
			return c.Send("❌ "+html.EscapeString(err.Error()), tele.ModeHTML)
		}
		return c.Send(msgAgentSwitched(h.getSession(c).GetLanguage(), h.agentTitle(c)), tele.ModeHTML)
	}
	text, menu := h.buildAgentMenu(c)
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleAgentMenuCallback opens the agent picker from the control panel.
func (h *Handler) HandleAgentMenuCallback(c tele.Context) error {
	_ = c.Respond()
	text, menu := h.buildAgentMenu(c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleSetAgentCallback processes agent selection button clicks.
func (h *Handler) HandleSetAgentCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		if err := h.switchAgent(c, cb.Data); err != nil {
			return c.Send("❌ " + html.EscapeString(err.Error()))
		}
	}
	text, menu := h.buildAgentMenu(c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) switchAgent(c tele.Context, name string) error {
	for _, a := range h.agents(c) {
		if a.Name == name {
			if h.runnerFor(c).IsRunning() {
				return fmt.Errorf("stop the running turn first (/stop)")
			}
			h.getSession(c).SetAgent(name)
			return nil
		}
	}
	var names []string
	for _, a := range h.agents(c) {
		names = append(names, a.Name)
	}
	return fmt.Errorf("unknown agent %q, configured: %s", name, strings.Join(names, ", "))
}

func (h *Handler) buildAgentMenu(c tele.Context) (string, *tele.ReplyMarkup) {
	lang := h.getSession(c).GetLanguage()
	current := h.agentName(c)

	var sb strings.Builder
	if lang == "en" {
		sb.WriteString("🤖 <b>Choose the agent for this topic</b>\n\n")
		sb.WriteString(fmt.Sprintf("• <b>Active:</b> <code>%s</code>\n\n", html.EscapeString(h.agentTitle(c))))
		sb.WriteString("Each topic keeps its own agent. Switching starts a new conversation.")
	} else {
		sb.WriteString("🤖 <b>Pilih agent untuk topik ini</b>\n\n")
		sb.WriteString(fmt.Sprintf("• <b>Aktif:</b> <code>%s</code>\n\n", html.EscapeString(h.agentTitle(c))))
		sb.WriteString("Setiap topik punya agent sendiri. Ganti agent = mulai percakapan baru.")
	}

	menu := &tele.ReplyMarkup{}
	var rows []tele.Row
	var row []tele.Btn
	for _, a := range h.agents(c) {
		label := a.Title
		if a.Name == current {
			label = "✅ " + label
		}
		row = append(row, menu.Data(label, "agent_set", a.Name))
		if len(row) == 2 {
			rows = append(rows, menu.Row(row...))
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, menu.Row(row...))
	}
	rows = append(rows, menu.Row(menu.Data("⬅️ Kembali ke Menu", "main_menu")))
	menu.Inline(rows...)
	return sb.String(), menu
}
