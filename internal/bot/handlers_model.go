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
	if args == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		text, menu := h.buildModelMenu(ctx)
		return c.Send(text, menu, tele.ModeHTML)
	}

	if args == "reset" || args == "default" {
		h.session.SetModel("")
		return c.Send("✅ Model override direset ke konfigurasi default CLI.")
	}

	h.session.SetModel(args)
	return c.Send(fmt.Sprintf("✅ Model override disetel ke: <b>%s</b>", html.EscapeString(args)), tele.ModeHTML)
}

// HandleSetModelCallback processes model selection inline button clicks.
func (h *Handler) HandleSetModelCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		h.session.SetModel(cb.Data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, menu := h.buildModelMenu(ctx)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleResetModelCallback resets model override back to CLI default.
func (h *Handler) HandleResetModelCallback(c tele.Context) error {
	_ = c.Respond()
	h.session.SetModel("")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, menu := h.buildModelMenu(ctx)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleModelMenuCallback navigates back to the model selection menu.
func (h *Handler) HandleModelMenuCallback(c tele.Context) error {
	_ = c.Respond()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, menu := h.buildModelMenu(ctx)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleRefreshModelCallback forces a fresh fetch of models from the CLI.
func (h *Handler) HandleRefreshModelCallback(c tele.Context) error {
	_ = c.Respond(&tele.CallbackResponse{
		Text: "⏳ Mengambil daftar model terbaru dari CLI...",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, _ = h.runner.RefreshAvailableModels(ctx)

	text, menu := h.buildModelMenu(ctx)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildModelMenu(ctx context.Context) (string, *tele.ReplyMarkup) {
	currentModel := h.session.GetModel()
	if currentModel == "" {
		currentModel = "default (CLI config)"
	}
	currentEffort := h.session.GetEffort()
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

	models, err := h.runner.GetAvailableModels(ctx)
	if err != nil || len(models) == 0 {
		models = []domain.ModelInfo{
			{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
			{ID: "gemini-3.8-flash-high", Name: "Gemini 3.8 Flash (High)"},
			{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6 (Thinking)"},
			{ID: "gpt-oss-120b-medium", Name: "GPT-OSS 120B (Medium)"},
		}
	}

	var rows []tele.Row
	for i := 0; i < len(models); i += 2 {
		var rowBtns []tele.Btn
		m1 := models[i]
		label1 := m1.Name
		if h.session.GetModel() == m1.ID {
			label1 = "✅ " + label1
		}
		btn1 := menu.Data(label1, "model_set", m1.ID)
		rowBtns = append(rowBtns, btn1)

		if i+1 < len(models) {
			m2 := models[i+1]
			label2 := m2.Name
			if h.session.GetModel() == m2.ID {
				label2 = "✅ " + label2
			}
			btn2 := menu.Data(label2, "model_set", m2.ID)
			rowBtns = append(rowBtns, btn2)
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
