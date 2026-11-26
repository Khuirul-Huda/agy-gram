package bot

import (
	"fmt"
	"html"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

// HandleAgent displays the backend agent selector menu.
func (h *Handler) HandleAgent(c tele.Context) error {
	text, menu := h.buildAgentMenu()
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleSetAgentCallback processes agent backend selection button clicks.
func (h *Handler) HandleSetAgentCallback(c tele.Context) error {
	_ = c.Respond()

	sw, isSwitcher := h.runner.(domain.BackendSwitcher)
	if !isSwitcher {
		return c.Send("⚠️ Backend switching tidak tersedia pada konfigurasi ini.")
	}

	cb := c.Callback()
	if cb == nil || cb.Data == "" {
		text, menu := h.buildAgentMenu()
		return safeEdit(c, text, menu, tele.ModeHTML)
	}

	if err := sw.SetBackend(cb.Data); err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal mengganti backend: %v", err))
	}

	text, menu := h.buildAgentMenu()
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildAgentMenu() (string, *tele.ReplyMarkup) {
	sw, isSwitcher := h.runner.(domain.BackendSwitcher)

	currentBackend := "agy"
	if isSwitcher {
		currentBackend = sw.GetBackend()
	}

	text := fmt.Sprintf(`🤖 <b>Pilih Backend Agent</b>

• <b>Backend Aktif:</b> <code>%s</code>

Pilih backend AI coding CLI yang ingin digunakan:
• <b>agy</b>: Antigravity CLI (streaming JSON, multi-model)
• <b>copilot</b>: GitHub Copilot CLI (plain-text output)`,
		html.EscapeString(currentBackend),
	)

	menu := &tele.ReplyMarkup{}

	agyLabel := "⚡ Antigravity (agy)"
	if currentBackend == "agy" {
		agyLabel = "✅ " + agyLabel
	}

	copilotLabel := "🐙 GitHub Copilot"
	if currentBackend == "copilot" {
		copilotLabel = "✅ " + copilotLabel
	}

	btnAgy := menu.Data(agyLabel, "agent_set", "agy")
	btnCopilot := menu.Data(copilotLabel, "agent_set", "copilot")
	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")

	if !isSwitcher {
		btnAgy = menu.Data("⚡ Antigravity (agy) — aktif", "agent_set", "agy")
		btnCopilot = menu.Data("🐙 GitHub Copilot — tidak tersedia", "agent_set", "copilot")
	}

	menu.Inline(
		menu.Row(btnAgy, btnCopilot),
		menu.Row(btnBack),
	)

	return text, menu
}
