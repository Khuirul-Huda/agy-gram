package bot

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

// HandleModel displays interactive inline buttons or updates the agent model.
func (h *Handler) HandleModel(c tele.Context) error {
	args := strings.TrimSpace(c.Message().Payload)
	session := h.getSession(c)
	if args == "" {
		ctx, cancel := context.WithTimeout(context.Background(), modelListTimeout)
		defer cancel()
		text, menu := h.buildModelMenuFor(ctx, c)
		return c.Send(text, menu, tele.ModeHTML)
	}

	if args == "reset" || args == "default" {
		session.SetModel("")
		return c.Send("✅ Model override direset ke konfigurasi default CLI.")
	}

	session.SetModel(args)
	return c.Send(fmt.Sprintf("✅ Model override disetel ke: <b>%s</b>", html.EscapeString(args)), tele.ModeHTML)
}

// HandleSetModelCallback processes model selection inline button clicks.
func (h *Handler) HandleSetModelCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		h.getSession(c).SetModel(cb.Data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelListTimeout)
	defer cancel()
	text, menu := h.buildModelMenuFor(ctx, c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleResetModelCallback resets model override back to CLI default.
func (h *Handler) HandleResetModelCallback(c tele.Context) error {
	_ = c.Respond()
	h.getSession(c).SetModel("")
	ctx, cancel := context.WithTimeout(context.Background(), modelListTimeout)
	defer cancel()
	text, menu := h.buildModelMenuFor(ctx, c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleModelMenuCallback navigates back to the model selection menu.
func (h *Handler) HandleModelMenuCallback(c tele.Context) error {
	_ = c.Respond()
	ctx, cancel := context.WithTimeout(context.Background(), modelListTimeout)
	defer cancel()
	text, menu := h.buildModelMenuFor(ctx, c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleRefreshModelCallback forces a fresh fetch of models from the CLI.
func (h *Handler) HandleRefreshModelCallback(c tele.Context) error {
	_ = c.Respond(&tele.CallbackResponse{
		Text: "⏳ Mengambil daftar model terbaru dari CLI...",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	_, _ = h.agentRunner(c).RefreshAvailableModels(ctx)

	text, menu := h.buildModelMenuFor(ctx, c)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// modelListTimeout bounds listing models; an ACP agent may need to start first.
const modelListTimeout = 30 * time.Second

// maxModelButtons keeps the menu usable for agents that list hundreds of models.
const maxModelButtons = 30

// buildModelMenu renders the menu for the main chat (kept for callers without a context).
func (h *Handler) buildModelMenu(ctx context.Context) (string, *tele.ReplyMarkup) {
	return h.renderModelMenu(ctx, h.session, h.runner, true)
}

// buildModelMenuFor renders the menu for the topic and agent of c.
func (h *Handler) buildModelMenuFor(ctx context.Context, c tele.Context) (string, *tele.ReplyMarkup) {
	session := h.getSession(c)
	agentName := h.agentName(c)
	return h.renderModelMenu(ctx, session, h.agentRunner(c), agentName == "agy")
}

func (h *Handler) renderModelMenu(ctx context.Context, session domain.SessionManager, runner domain.AgentRunner, agyFallback bool) (string, *tele.ReplyMarkup) {
	currentModel := session.GetModel()
	if currentModel == "" {
		currentModel = "default (CLI config)"
	}
	currentEffort := session.GetEffort()
	if currentEffort == "" {
		currentEffort = "default"
	}

	text := fmt.Sprintf(`🤖 <b>Pengaturan Model & Reasoning Effort</b>

• <b>Model Aktif:</b> <code>%s</code>
• <b>Reasoning Effort:</b> <code>%s</code>

Pilih model di bawah atau ubah reasoning effort:`,
		html.EscapeString(currentModel),
		html.EscapeString(currentEffort),
	)

	menu := &tele.ReplyMarkup{}

	models, err := runner.GetAvailableModels(ctx)
	if (err != nil || len(models) == 0) && agyFallback {
		models = []domain.ModelInfo{
			{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
			{ID: "gemini-3.8-flash-high", Name: "Gemini 3.8 Flash (High)"},
			{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6 (Thinking)"},
			{ID: "gpt-oss-120b-medium", Name: "GPT-OSS 120B (Medium)"},
		}
	}

	// Telegram callback data holds 64 bytes, so very long model ids get no button.
	var usable []domain.ModelInfo
	for _, m := range models {
		if len(m.ID) <= 50 {
			usable = append(usable, m)
		}
	}
	if len(usable) > maxModelButtons || len(usable) < len(models) {
		text += fmt.Sprintf("\n\n<i>%d model tersedia; tombol menampilkan %d pertama. Model lain: kirim</i> <code>/model id-model</code>.", len(models), min(len(usable), maxModelButtons))
		if len(usable) > maxModelButtons {
			usable = usable[:maxModelButtons]
		}
	}

	var rows []tele.Row
	for i := 0; i < len(usable); i += 2 {
		var rowBtns []tele.Btn
		for _, m := range usable[i:min(i+2, len(usable))] {
			label := truncateRunes(m.Name, 40, "…")
			if session.GetModel() == m.ID {
				label = "✅ " + label
			}
			rowBtns = append(rowBtns, menu.Data(label, "model_set", m.ID))
		}
		rows = append(rows, menu.Row(rowBtns...))
	}

	btnEffort := menu.Data(fmt.Sprintf("🎯 Atur Effort (%s)", currentEffort), "effort_menu")
	btnRefresh := menu.Data("🔄 Sync Models", "model_refresh")
	btnReset := menu.Data("⚙️ Reset Default", "model_reset")
	btnBack := menu.Data("⬅️ Kembali ke Menu Utama", "main_menu")

	rows = append(rows, menu.Row(btnEffort, btnRefresh), menu.Row(btnReset, btnBack))

	menu.Inline(rows...)
	return text, menu
}
