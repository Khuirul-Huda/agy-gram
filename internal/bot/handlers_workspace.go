package bot

import (
	"fmt"
	"html"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Khuirul-Huda/agy-gram/internal/config"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	tele "gopkg.in/telebot.v3"
)

// HandleSessions lists recent conversation sessions for easy switching.
func (h *Handler) HandleSessions(c tele.Context) error {
	text, menu := h.buildSessionsMenu(h.getSession(c), 0)
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleSessionsCallback handles navigation and pagination of session history.
func (h *Handler) HandleSessionsCallback(c tele.Context) error {
	_ = c.Respond()
	text, menu := h.buildSessionsMenu(h.getSession(c), 0)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleSessionSwitchCallback activates an existing historical session.
func (h *Handler) HandleSessionSwitchCallback(c tele.Context) error {
	_ = c.Respond()
	cb := c.Callback()
	if cb == nil || cb.Data == "" {
		return nil
	}

	convID := cb.Data
	if h.runnerFor(c).IsRunning() {
		return c.Send("⏳ Stop the running turn first (/stop).")
	}
	if err := h.getSession(c).SwitchSession(convID); err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal beralih ke sesi <code>%s</code>: %v", convID, err), tele.ModeHTML)
	}

	shortID := convID
	if len(shortID) > 10 {
		shortID = shortID[:10] + "..."
	}

	msg := fmt.Sprintf("✅ <b>Beralih ke sesi:</b> <code>%s</code>\nInstruksi berikutnya akan melanjutkan konteks sesi ini.", shortID)
	menu := &tele.ReplyMarkup{}
	btnMenu := menu.Data("🎮 Panel Kontrol", "main_menu")
	menu.Inline(menu.Row(btnMenu))

	return safeEdit(c, msg, menu, tele.ModeHTML)
}

func (h *Handler) buildSessionsMenu(s domain.SessionManager, page int) (string, *tele.ReplyMarkup) {
	menu := &tele.ReplyMarkup{}

	sessions, err := s.ListSessions(10)
	if err != nil || len(sessions) == 0 {
		btnNew := menu.Data("➕ Sesi Baru", "cmd_new")
		btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")
		menu.Inline(menu.Row(btnNew), menu.Row(btnBack))
		return "📂 <b>Riwayat Sesi Percakapan</b>\n\nBelum ada riwayat sesi yang tersimpan.", menu
	}

	currentConvID := s.GetConversationID()
	var rows []tele.Row

	var sb strings.Builder
	sb.WriteString("📂 <b>Daftar Sesi Percakapan Sebelumnya:</b>\n\n")

	for idx, s := range sessions {
		shortID := s.ConversationID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		title := s.Title
		if title == "" {
			title = shortID
		}
		if len(title) > 20 {
			title = title[:17] + "..."
		}

		timeStr := s.UpdatedAt.Format("02 Jan 15:04")
		prefix := "▫️"
		if s.ConversationID == currentConvID {
			prefix = "👉 (Aktif)"
		}

		sb.WriteString(fmt.Sprintf("%s <b>%s</b> [<code>%s</code>] - <i>%s</i>\n", prefix, title, shortID, timeStr))

		btnLabel := fmt.Sprintf("▶️ %s (%s)", title, timeStr)
		if s.ConversationID == currentConvID {
			btnLabel = "✅ " + btnLabel
		}
		btn := menu.Data(btnLabel, "session_switch", s.ConversationID)
		rows = append(rows, menu.Row(btn))

		if idx >= 6 {
			break
		}
	}

	btnNew := menu.Data("➕ Buat Sesi Baru", "cmd_new")
	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")
	rows = append(rows, menu.Row(btnNew, btnBack))

	menu.Inline(rows...)
	return sb.String(), menu
}

// HandleWorkspace displays available workspaces or updates current workspace.
func (h *Handler) HandleWorkspace(c tele.Context) error {
	s := h.getSession(c)
	args := strings.TrimSpace(c.Message().Payload)
	if args != "" {
		s.SetWorkspace(args)
		return c.Send(fmt.Sprintf("📁 Workspace disetel ke: <code>%s</code>", html.EscapeString(args)), tele.ModeHTML)
	}

	text, menu := h.buildWorkspaceMenuFor(s)
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleWorkspaceCallback handles interactive workspace switching.
// The callback data is the index of the workspace in the configured list.
func (h *Handler) HandleWorkspaceCallback(c tele.Context) error {
	_ = c.Respond()
	s := h.getSession(c)
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		if ws, ok := h.workspaceByIndex(cb.Data); ok {
			s.SetWorkspace(ws.Path)
		}
	}

	text, menu := h.buildWorkspaceMenuFor(s)
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildWorkspaceMenu() (string, *tele.ReplyMarkup) {
	return h.buildWorkspaceMenuFor(h.session)
}

func (h *Handler) workspaceByIndex(data string) (config.Workspace, bool) {
	idx, err := strconv.Atoi(data)
	if err != nil || idx < 0 || idx >= len(h.settings.Workspaces) {
		return config.Workspace{}, false
	}
	return h.settings.Workspaces[idx], true
}

func (h *Handler) buildWorkspaceMenuFor(s domain.SessionManager) (string, *tele.ReplyMarkup) {
	currentWs := h.workspaceFor(s)

	text := fmt.Sprintf(`📁 <b>Pengaturan Target Workspace</b>

• <b>Workspace Aktif:</b> <code>%s</code>

Pilih direktori kerja yang ingin dikelola oleh Antigravity CLI (daftar diatur lewat <code>WORKSPACES</code> di .env), atau kirim <code>/workspace /path/lain</code>:`, html.EscapeString(currentWs))

	menu := &tele.ReplyMarkup{}

	var rows []tele.Row
	for i, ws := range h.settings.Workspaces {
		label := fmt.Sprintf("📁 %s (%s)", ws.Name, ws.Path)
		if filepath.Clean(currentWs) == filepath.Clean(ws.Path) {
			label = "✅ " + label
		}
		rows = append(rows, menu.Row(menu.Data(label, "ws_set", strconv.Itoa(i))))
	}

	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")
	rows = append(rows, menu.Row(btnBack))

	menu.Inline(rows...)
	return text, menu
}
