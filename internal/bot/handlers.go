package bot

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/config"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	"github.com/Khuirul-Huda/agy-gram/internal/storage"
	tele "gopkg.in/telebot.v3"
)

const restartMarkerFile = "/tmp/agy_gram_restarting"

func markRestarting(userID int64) {
	_ = os.WriteFile(restartMarkerFile, []byte(strconv.FormatInt(userID, 10)), 0644)
}

// CheckAndNotifyRestart checks if agy-gram was restarted and sends a recovery confirmation and any unsent AGY replies.
func CheckAndNotifyRestart(b *tele.Bot, session domain.SessionManager, cfg *config.Config, store ...*storage.BoltStore) {
	data, err := os.ReadFile(restartMarkerFile)
	hasMarker := err == nil
	if hasMarker {
		_ = os.Remove(restartMarkerFile)
	}

	var targetUserID int64
	if hasMarker {
		userIDStr := strings.TrimSpace(string(data))
		if id, err := strconv.ParseInt(userIDStr, 10, 64); err == nil && id > 0 {
			targetUserID = id
		}
	}
	if targetUserID == 0 && session != nil && session.GetLastUserID() > 0 {
		targetUserID = session.GetLastUserID()
	}
	if targetUserID == 0 && cfg != nil && len(cfg.AllowedUserIDs) > 0 {
		for uid := range cfg.AllowedUserIDs {
			targetUserID = uid
			break
		}
	}

	if targetUserID == 0 {
		return
	}

	user := &tele.User{ID: targetUserID}

	if hasMarker {
		msg := "🚀 <b>Agent-Gram berhasil direstart dan sudah kembali online!</b>\nSilakan lanjutkan instruksi Anda."
		if session != nil {
			if convID := session.GetConversationID(); convID != "" {
				msg += fmt.Sprintf("\n\n📌 <b>Sesi Aktif:</b> <code>%s</code> (tersambung kembali)", convID)
			}
		}

		menu := &tele.ReplyMarkup{}
		btnMenu := menu.Data("🎮 Panel Kontrol", "main_menu")
		menu.Inline(menu.Row(btnMenu))

		_, err = b.Send(user, msg, menu, tele.ModeHTML)
		if err != nil {
			slog.Warn("Failed to send post-restart notification", "error", err, "user_id", targetUserID)
		} else {
			slog.Info("Sent post-restart notification", "user_id", targetUserID)
		}
	}

	// 1. Check if there was an in-flight active turn that was interrupted by the restart
	if len(store) > 0 && store[0] != nil {
		sStore := store[0]
		activeTurns, _ := sStore.LoadActiveTurns()
		for i := range activeTurns {
			activeTurn := &activeTurns[i]
			slog.Info("Found interrupted active turn from prior execution", "chat_id", activeTurn.ChatID, "thread_id", activeTurn.ThreadID, "msg_id", activeTurn.MessageID)
			topicSession := session
			if session != nil {
				topicSession = session.ForTopic(activeTurn.ChatID, activeTurn.ThreadID)
			}

			var delivered bool
			if activeTurn.ConversationID != "" {
				if resp, rErr := agent.GetLatestAssistantResponse(activeTurn.ConversationID); rErr == nil && resp != nil {
					lastDelivered := topicSession.GetLastDeliveredStepIndex()
					if resp.StepIndex > lastDelivered && strings.TrimSpace(resp.Content) != "" {
						slog.Info("Interrupted turn had completed response in transcript, delivering to user", "step", resp.StepIndex)
						msg := &tele.Message{ID: activeTurn.MessageID, Chat: &tele.Chat{ID: activeTurn.ChatID}}
						cleanOutput, _ := ExtractInteractiveButtons(resp.Content)
						cleanOutput = FormatMarkdownTables(cleanOutput)
						chunks := SplitMessage(cleanOutput)
						if len(chunks) > 0 {
							firstChunkHTML := "📬 <b>Balasan dari AGY (sebelum restart):</b>\n\n" + MarkdownToTelegramHTML(chunks[0])
							_, _ = safeEditMessage(b, msg, firstChunkHTML, tele.ModeHTML)
							for i := 1; i < len(chunks); i++ {
								_, _ = b.Send(&tele.Chat{ID: activeTurn.ChatID}, MarkdownToTelegramHTML(chunks[i]), withThread(activeTurn.ThreadID, tele.ModeHTML)...)
							}
						}
						topicSession.SetLastDeliveredStepIndex(resp.StepIndex)
						delivered = true
					}
				}
			}

			// If turn was interrupted mid-stream and never completed, update pending message with 1-click resume button
			if !delivered {
				targetMsg := &tele.Message{ID: activeTurn.MessageID, Chat: &tele.Chat{ID: activeTurn.ChatID}}
				menu := &tele.ReplyMarkup{}
				btnResume := menu.Data("▶️ Lanjutkan Instruksi Ini", "turn_resume", activeTurn.ConversationID)
				menu.Inline(menu.Row(btnResume))

				notice := fmt.Sprintf("⚠️ <b>Service telah direstart saat instruksi ini sedang diproses:</b>\n<i>\"%s\"</i>\n\nKonteks percakapan tetap tersimpan aman di server. Klik tombol di bawah untuk melanjutkan.", html.EscapeString(activeTurn.Prompt))
				_, _ = safeEditMessage(b, targetMsg, notice, menu, tele.ModeHTML)
			}
		}
		_ = sStore.ClearActiveTurn()
	}

	// 2. Fallback check if there was an undelivered response in transcript without active turn marker
	if session != nil {
		if convID := session.GetConversationID(); convID != "" {
			lastDelivered := session.GetLastDeliveredStepIndex()
			if resp, err := agent.GetLatestAssistantResponse(convID); err == nil && resp != nil {
				if resp.StepIndex > lastDelivered && strings.TrimSpace(resp.Content) != "" {
					slog.Info("Delivering unsent AGY response after restart", "step_index", resp.StepIndex, "last_delivered", lastDelivered)

					header := "📬 <b>Balasan dari AGY (sebelum restart):</b>\n\n"
					if session.GetLanguage() == "en" {
						header = "📬 <b>Response from AGY (before restart):</b>\n\n"
					}

					cleanOutput, _ := ExtractInteractiveButtons(resp.Content)
					cleanOutput = FormatMarkdownTables(cleanOutput)
					chunks := SplitMessage(cleanOutput)
					for i, chunk := range chunks {
						htmlContent := MarkdownToTelegramHTML(chunk)
						if i == 0 {
							htmlContent = header + htmlContent
						}
						_, _ = b.Send(user, htmlContent, tele.ModeHTML)
					}

					session.SetLastDeliveredStepIndex(resp.StepIndex)
				}
			}
		}
	}
}

func safeEdit(c tele.Context, what interface{}, opts ...interface{}) error {
	err := c.Edit(what, opts...)
	if err != nil {
		if strings.Contains(err.Error(), "message is not modified") {
			return nil
		}
	}
	return err
}

// Handler holds dependencies for processing Telegram bot commands and messages.
type Handler struct {
	runner      domain.AgentRunner
	session     domain.SessionManager
	monitor     domain.MetricsCollector
	store       *storage.BoltStore
	choiceCache sync.Map
	choiceSeq   atomic.Uint64
	permissions sync.Map // pending permission prompts, by short key
	settings    Settings
}

// Settings holds the deployment-specific values the handlers need, so no
// personal paths or commands live in code.
type Settings struct {
	// DefaultWorkspace is used when a session has no workspace yet.
	DefaultWorkspace string
	// Workspaces are offered as shortcuts in the workspace menu.
	Workspaces []config.Workspace
	// RestartCommand is run (via sh -c) by /restart.
	RestartCommand string
	// EdgeTTSBin is the edge-tts binary for voice replies; empty means PATH.
	EdgeTTSBin string
}

// Configure applies deployment settings. Call it once before the bot starts.
func (h *Handler) Configure(s Settings) {
	h.settings = s
}

// NewHandler creates a new Handler instance with optional bolt store for recovery journaling.
func NewHandler(runner domain.AgentRunner, session domain.SessionManager, monitor domain.MetricsCollector, store ...*storage.BoltStore) *Handler {
	var sStore *storage.BoltStore
	if len(store) > 0 {
		sStore = store[0]
	}
	return &Handler{
		runner:  runner,
		session: session,
		monitor: monitor,
		store:   sStore,
	}
}

// HandleStart sends the welcome message and interactive menu.
func (h *Handler) HandleStart(c tele.Context) error {
	return h.HandleMenu(c)
}

// HandleMenu renders the central interactive control panel dashboard.
func (h *Handler) HandleMenu(c tele.Context) error {
	text, menu := h.buildMainMenu(h.getSession(c))
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleMenuCallback refreshes or navigates back to the main menu.
func (h *Handler) HandleMenuCallback(c tele.Context) error {
	_ = c.Respond()
	text, menu := h.buildMainMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildMainMenu(s domain.SessionManager) (string, *tele.ReplyMarkup) {
	currentMode := s.GetMode()
	if currentMode == "" {
		currentMode = "auto"
	}
	currentModel := s.GetModel()
	if currentModel == "" {
		currentModel = "default"
	}
	currentEffort := s.GetEffort()
	if currentEffort == "" {
		currentEffort = "default"
	}
	thinkingStatus := "OFF"
	if s.IsThinkingEnabled() {
		thinkingStatus = "ON"
	}

	sessionStatus := "Baru (Fresh)"
	if s.ShouldContinue() {
		convID := s.GetConversationID()
		if convID != "" {
			shortID := convID
			if len(shortID) > 8 {
				shortID = shortID[:8] + "..."
			}
			sessionStatus = fmt.Sprintf("Aktif (<code>%s</code>)", shortID)
		} else {
			sessionStatus = "Aktif (Continue)"
		}
	}

	currentWs := h.workspaceFor(s)

	text := fmt.Sprintf(`🎮 <b>Agent-Gram Control Panel</b>

• <b>Workspace:</b> <code>%s</code>
• <b>Model:</b> <code>%s</code>
• <b>Effort:</b> <code>%s</code>
• <b>Mode:</b> <code>%s</code>
• <b>Thinking:</b> <code>%s</code>
• <b>Session:</b> %s

<i>Gunakan tombol di bawah untuk mengubah pengaturan secara instan:</i>`,
		html.EscapeString(currentWs),
		html.EscapeString(currentModel),
		html.EscapeString(currentEffort),
		html.EscapeString(currentMode),
		thinkingStatus,
		sessionStatus,
	)

	menu := &tele.ReplyMarkup{}

	btnAgent := menu.Data("🧩 Agent", "agent_menu")
	btnModel := menu.Data(fmt.Sprintf("🤖 Model: %s", currentModel), "model_menu")
	btnEffort := menu.Data(fmt.Sprintf("🎯 Effort: %s", currentEffort), "effort_menu")
	btnMode := menu.Data(fmt.Sprintf("🔄 Mode: %s", currentMode), "mode_menu")
	btnThinking := menu.Data(fmt.Sprintf("🧠 Thinking: %s", thinkingStatus), "thinking_menu")
	btnSessions := menu.Data("📂 Riwayat Sesi", "cmd_sessions")
	btnWorkspace := menu.Data("📁 Workspace", "cmd_workspace")
	btnStatus := menu.Data("📊 Status Server", "cmd_status")
	btnUsage := menu.Data("📈 Quota / Usage", "cmd_usage")
	btnNewSession := menu.Data("🧹 Reset Sesi", "cmd_new")
	btnRestart := menu.Data("♻️ Restart Bot", "cmd_restart")
	btnStop := menu.Data("🛑 Stop Agent", "cmd_stop")

	menu.Inline(
		menu.Row(btnAgent),
		menu.Row(btnModel, btnEffort),
		menu.Row(btnMode, btnThinking),
		menu.Row(btnSessions, btnWorkspace),
		menu.Row(btnStatus, btnUsage),
		menu.Row(btnNewSession, btnRestart),
		menu.Row(btnStop),
	)

	return text, menu
}

// HandleRestart gracefully restarts agy-gram via deferred detached shell command.
func (h *Handler) HandleRestart(c tele.Context) error {
	sender := c.Sender()
	if sender != nil {
		markRestarting(sender.ID)
		h.session.SetLastUserID(sender.ID)
	}

	_ = c.Send("♻️ <b>Memulai restart Agent-Gram...</b>\nBot akan offline beberapa detik dan segera memberi tahu Anda setelah kembali aktif.", tele.ModeHTML)

	// Execute detached restart command after 1.5 second delay
	go func() {
		time.Sleep(1500 * time.Millisecond)
		restart := h.settings.RestartCommand
		if restart == "" {
			restart = "pm2 restart agy-gram"
		}
		cmd := exec.Command("sh", "-c", "sleep 1 && "+restart)
		_ = cmd.Start()
	}()

	return nil
}

// HandleNewCallback resets the conversation session and refreshes menu.
func (h *Handler) HandleNewCallback(c tele.Context) error {
	s := h.getSession(c)
	_ = c.Respond(&tele.CallbackResponse{Text: "Sesi percakapan berhasil direset."})
	s.Reset()
	text, menu := h.buildMainMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleStatusCallback renders status into the message.
func (h *Handler) HandleStatusCallback(c tele.Context) error {
	s := h.getSession(c)
	_ = c.Respond()
	status, err := h.monitor.Collect()
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal membaca status: %v", err))
	}

	mode := s.GetMode()
	if mode == "" {
		mode = "auto"
	}
	model := s.GetModel()
	if model == "" {
		model = "default (CLI config)"
	}
	effort := s.GetEffort()
	if effort == "" {
		effort = "default"
	}

	sessionStatus := "Baru (Fresh)"
	if s.ShouldContinue() {
		sessionStatus = "Aktif (Continue)"
	}

	thinkingStatus := "OFF"
	if s.IsThinkingEnabled() {
		thinkingStatus = "ON"
	}

	msg := fmt.Sprintf(`🖥️ <b>Server & Agent Status</b>

<b>Hardware & Host:</b>
• <b>CPU:</b> %s
• <b>Uptime:</b> %s
• <b>RAM:</b> %s
• <b>ZRAM Swap:</b> %s
• <b>Disk (/):</b> %s

<b>Antigravity Config:</b>
• <b>Agent State:</b> %s
• <b>Session:</b> %s
• <b>Mode:</b> %s
• <b>Model:</b> %s
• <b>Reasoning Effort:</b> %s
• <b>Verbose Thinking:</b> %s`,
		html.EscapeString(status.CPUModel),
		html.EscapeString(status.Uptime),
		html.EscapeString(status.MemoryUsage),
		html.EscapeString(status.SwapUsage),
		html.EscapeString(status.DiskUsage),
		html.EscapeString(status.AgentStatus),
		html.EscapeString(sessionStatus),
		html.EscapeString(mode),
		html.EscapeString(model),
		html.EscapeString(effort),
		thinkingStatus,
	)

	menu := &tele.ReplyMarkup{}
	btnRefresh := menu.Data("🔄 Refresh", "cmd_status")
	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")
	menu.Inline(menu.Row(btnRefresh, btnBack))

	return safeEdit(c, msg, menu, tele.ModeHTML)
}

// HandleStopCallback terminates active agent.
func (h *Handler) HandleStopCallback(c tele.Context) error {
	runner := h.runnerFor(c)
	if !runner.IsRunning() {
		_ = c.Respond(&tele.CallbackResponse{Text: "Tidak ada proses agent yang sedang berjalan."})
		return nil
	}

	if runner.CancelCurrent() {
		_ = c.Respond(&tele.CallbackResponse{Text: "Proses agent berhasil dihentikan."})
		return c.Send("🛑 <b>Proses agent berhasil dihentikan paksa.</b>", tele.ModeHTML)
	}

	_ = c.Respond(&tele.CallbackResponse{Text: "Gagal menghentikan agent."})
	return nil
}

// HandleHelp displays available commands and usage guide with quick action buttons.
func (h *Handler) HandleHelp(c tele.Context) error {
	s := h.getSession(c)
	lang := s.GetLanguage()
	menu := &tele.ReplyMarkup{}
	btnMenu := menu.Data("🎮 Panel Kontrol", "main_menu")
	btnStatus := menu.Data("📊 Status Server", "cmd_status")
	menu.Inline(menu.Row(btnMenu, btnStatus))
	return c.Send(msgHelp(lang), menu, tele.ModeHTML)
}

// HandleNew resets the agent conversation context.
func (h *Handler) HandleNew(c tele.Context) error {
	s := h.getSession(c)
	s.Reset()
	lang := s.GetLanguage()
	return c.Send(msgNewSession(lang), tele.ModeHTML)
}

// HandleStatus reports host server hardware resources and agent status.
func (h *Handler) HandleStatus(c tele.Context) error {
	s := h.getSession(c)
	status, err := h.monitor.Collect()
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal membaca status sistem: %v", err))
	}

	mode := s.GetMode()
	if mode == "" {
		mode = "default"
	}
	model := s.GetModel()
	if model == "" {
		model = "default (CLI config)"
	}
	effort := s.GetEffort()
	if effort == "" {
		effort = "default"
	}

	sessionStatus := "Baru (Next: Fresh)"
	if s.ShouldContinue() {
		convID := s.GetConversationID()
		if convID != "" {
			shortID := convID
			if len(shortID) > 8 {
				shortID = shortID[:8] + "..."
			}
			sessionStatus = fmt.Sprintf("Aktif (<code>%s</code>)", shortID)
		} else {
			sessionStatus = "Aktif (Next: Continue)"
		}
	}

	thinkingStatus := "OFF"
	if s.IsThinkingEnabled() {
		thinkingStatus = "ON"
	}

	msg := fmt.Sprintf(`🖥️ <b>Server & Agent Status</b>

<b>Hardware & Host:</b>
• <b>CPU:</b> %s
• <b>Uptime:</b> %s
• <b>RAM:</b> %s
• <b>ZRAM Swap:</b> %s
• <b>Disk (/):</b> %s

<b>Antigravity Config:</b>
• <b>Agent State:</b> %s
• <b>Session:</b> %s
• <b>Mode:</b> %s
• <b>Model:</b> %s
• <b>Reasoning Effort:</b> %s
• <b>Verbose Thinking:</b> %s`,
		html.EscapeString(status.CPUModel),
		html.EscapeString(status.Uptime),
		html.EscapeString(status.MemoryUsage),
		html.EscapeString(status.SwapUsage),
		html.EscapeString(status.DiskUsage),
		html.EscapeString(status.AgentStatus),
		html.EscapeString(sessionStatus),
		html.EscapeString(mode),
		html.EscapeString(model),
		html.EscapeString(effort),
		thinkingStatus,
	)

	menu := &tele.ReplyMarkup{}
	btnRefresh := menu.Data("🔄 Refresh", "cmd_status")
	btnUsage := menu.Data("📈 Quota / Usage", "cmd_usage")
	btnMenu := menu.Data("🎮 Panel Kontrol", "main_menu")
	menu.Inline(menu.Row(btnRefresh, btnUsage), menu.Row(btnMenu))

	return c.Send(msg, menu, tele.ModeHTML)
}

// HandleUsage fetches and renders Antigravity quota and usage limits.
func (h *Handler) HandleUsage(c tele.Context) error {
	msg, menu, err := h.buildUsageView(h.agentRunner(c))
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal mengambil status usage: %v", err))
	}
	return c.Send(msg, menu, tele.ModeHTML)
}

// HandleUsageCallback handles the inline callback for refreshing / viewing quota usage.
func (h *Handler) HandleUsageCallback(c tele.Context) error {
	_ = c.Respond()
	msg, menu, err := h.buildUsageView(h.agentRunner(c))
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal mengambil status usage: %v", err))
	}
	return safeEdit(c, msg, menu, tele.ModeHTML)
}

func (h *Handler) buildUsageView(runner domain.AgentRunner) (string, *tele.ReplyMarkup, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	quota, err := runner.GetUsage(ctx)
	if err != nil {
		return "", nil, err
	}

	renderBar := func(fraction float64) string {
		totalBlocks := 10
		filled := int(fraction*float64(totalBlocks) + 0.5)
		if filled > totalBlocks {
			filled = totalBlocks
		}
		if filled < 0 {
			filled = 0
		}
		empty := totalBlocks - filled

		var bar strings.Builder
		for i := 0; i < filled; i++ {
			if fraction < 0.20 {
				bar.WriteString("🟥")
			} else if fraction < 0.50 {
				bar.WriteString("🟨")
			} else {
				bar.WriteString("🟩")
			}
		}
		for i := 0; i < empty; i++ {
			bar.WriteString("⬜")
		}
		return bar.String()
	}

	wibLoc := time.FixedZone("WIB", 7*3600)

	var sb strings.Builder
	sb.WriteString("📈 <b>Antigravity Quota & Rate Limits</b>\n\n")

	for _, g := range quota.Groups {
		sb.WriteString(fmt.Sprintf("🔹 <b>%s</b>\n", html.EscapeString(g.Name)))
		if g.Description != "" {
			sb.WriteString(fmt.Sprintf("<i>%s</i>\n", html.EscapeString(g.Description)))
		}

		for _, b := range g.Buckets {
			pct := int(b.RemainingFraction*100 + 0.5)
			bar := renderBar(b.RemainingFraction)

			resetStr := "-"
			if !b.ResetTime.IsZero() {
				localReset := b.ResetTime.In(wibLoc)
				resetStr = localReset.Format("02 Jan 15:04 WIB")
				// Hitung sisa waktu
				dur := time.Until(b.ResetTime)
				if dur > 0 {
					hours := int(dur.Hours())
					mins := int(dur.Minutes()) % 60
					if hours > 24 {
						days := hours / 24
						hours = hours % 24
						resetStr += fmt.Sprintf(" (dalam %dh %dj)", days, hours)
					} else if hours > 0 {
						resetStr += fmt.Sprintf(" (dalam %dj %dm)", hours, mins)
					} else {
						resetStr += fmt.Sprintf(" (dalam %dm)", mins)
					}
				}
			}

			sb.WriteString(fmt.Sprintf("• <b>%s:</b> <code>%d%%</code>\n  %s\n  ⏳ Reset: <code>%s</code>\n",
				html.EscapeString(b.Name),
				pct,
				bar,
				html.EscapeString(resetStr),
			))
		}
		sb.WriteString("\n")
	}

	menu := &tele.ReplyMarkup{}
	btnRefresh := menu.Data("🔄 Refresh", "cmd_usage")
	btnMenu := menu.Data("🎮 Panel Kontrol", "main_menu")
	menu.Inline(menu.Row(btnRefresh, btnMenu))

	return strings.TrimRight(sb.String(), "\n"), menu, nil
}

// HandleMode displays interactive mode buttons or updates the agent execution mode.
func (h *Handler) HandleMode(c tele.Context) error {
	args := strings.TrimSpace(c.Message().Payload)
	if args == "" {
		text, menu := h.buildModeMenuFor(h.getSession(c))
		return c.Send(text, menu, tele.ModeHTML)
	}

	validModes := map[string]bool{"auto": true, "plan": true, "accept-edits": true}
	if !validModes[args] {
		return c.Send("❌ Mode tidak valid. Pilihan: <code>auto</code>, <code>plan</code>, <code>accept-edits</code>", tele.ModeHTML)
	}

	h.getSession(c).SetMode(args)
	return c.Send(fmt.Sprintf("✅ Mode eksekusi diubah menjadi: <b>%s</b>", html.EscapeString(args)), tele.ModeHTML)
}

// HandleSetModeCallback processes mode selection inline button clicks.
func (h *Handler) HandleSetModeCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		h.getSession(c).SetMode(cb.Data)
	}
	text, menu := h.buildModeMenuFor(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildModeMenu() (string, *tele.ReplyMarkup) {
	return h.buildModeMenuFor(h.session)
}

func (h *Handler) buildModeMenuFor(session domain.SessionManager) (string, *tele.ReplyMarkup) {
	currentMode := session.GetMode()
	if currentMode == "" {
		currentMode = "auto"
	}

	text := fmt.Sprintf(`🔄 <b>Pilih Mode Eksekusi Agent</b>

• <b>Mode Aktif:</b> <code>%s</code>

Pilih mode di bawah:
• <b>auto</b>: Agent bekerja sendiri. Perintah aman langsung jalan; perintah berisiko dan file di luar workspace minta izin lewat tombol.
• <b>plan</b>: Agent hanya menyusun rencana tindakan tanpa eksekusi.
• <b>accept-edits</b>: Agent boleh mengedit file, tapi minta izin sebelum menjalankan perintah.`, html.EscapeString(currentMode))
	if session.GetLanguage() == "en" {
		text = fmt.Sprintf(`🔄 <b>Choose the agent's mode</b>

• <b>Active mode:</b> <code>%s</code>

• <b>auto</b>: the agent works on its own. Safe commands run; risky commands and files outside the workspace ask you with buttons.
• <b>plan</b>: the agent only writes a plan, it changes nothing.
• <b>accept-edits</b>: the agent may edit files but asks before running commands.`, html.EscapeString(currentMode))
	}

	menu := &tele.ReplyMarkup{}
	modes := []struct {
		id   string
		name string
	}{
		{"auto", "⚡ Auto"},
		{"plan", "📋 Plan"},
		{"accept-edits", "✏️ Accept-Edits"},
	}

	var rowBtns []tele.Btn
	for _, m := range modes {
		label := m.name
		if currentMode == m.id {
			label = "✅ " + label
		}
		rowBtns = append(rowBtns, menu.Data(label, "mode_set", m.id))
	}

	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")
	menu.Inline(menu.Row(rowBtns...), menu.Row(btnBack))
	return text, menu
}

// HandleEffort displays interactive inline buttons or updates the reasoning effort.
func (h *Handler) HandleEffort(c tele.Context) error {
	s := h.getSession(c)
	args := strings.ToLower(strings.TrimSpace(c.Message().Payload))
	if args == "" {
		text, menu := h.buildEffortMenu(h.getSession(c))
		return c.Send(text, menu, tele.ModeHTML)
	}

	if args == "reset" || args == "default" {
		s.SetEffort("")
		return c.Send("✅ Reasoning effort direset ke konfigurasi default CLI.")
	}

	validEfforts := map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	if !validEfforts[args] {
		return c.Send("❌ Tingkat effort tidak valid. Pilihan: <code>low</code>, <code>medium</code>, <code>high</code>, <code>xhigh</code>, <code>max</code>, atau <code>default</code>", tele.ModeHTML)
	}

	s.SetEffort(args)
	return c.Send(fmt.Sprintf("✅ Reasoning effort disetel ke: <b>%s</b>", html.EscapeString(args)), tele.ModeHTML)
}

// HandleEffortMenuCallback opens the reasoning effort selection menu.
func (h *Handler) HandleEffortMenuCallback(c tele.Context) error {
	_ = c.Respond()
	text, menu := h.buildEffortMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleSetEffortCallback processes reasoning effort inline button clicks.
func (h *Handler) HandleSetEffortCallback(c tele.Context) error {
	s := h.getSession(c)
	_ = c.Respond()
	if cb := c.Callback(); cb != nil {
		if cb.Data == "default" {
			s.SetEffort("")
		} else if cb.Data != "" {
			s.SetEffort(cb.Data)
		}
	}
	text, menu := h.buildEffortMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

// HandleLang displays interactive language buttons or updates the interface language.
func (h *Handler) HandleLang(c tele.Context) error {
	args := strings.ToLower(strings.TrimSpace(c.Message().Payload))
	if args == "id" || args == "indonesia" {
		h.setLanguage(c, "id")
		return c.Send("✅ Bahasa antarmuka diubah ke <b>Bahasa Indonesia</b> 🇮🇩.", tele.ModeHTML)
	}
	if args == "en" || args == "english" {
		h.setLanguage(c, "en")
		return c.Send("✅ Interface language switched to <b>English</b> 🇬🇧.", tele.ModeHTML)
	}

	text, menu := h.buildLangMenu(h.getSession(c))
	return c.Send(text, menu, tele.ModeHTML)
}

// HandleSetLangCallback processes language selection button clicks.
func (h *Handler) HandleSetLangCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		h.setLanguage(c, cb.Data)
	}
	text, menu := h.buildLangMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildLangMenu(s domain.SessionManager) (string, *tele.ReplyMarkup) {
	currentLang := s.GetLanguage()
	text := `🌐 <b>Pilih Bahasa / Select Language</b>

Silakan pilih bahasa antarmuka bot / Please select the bot interface language:`

	menu := &tele.ReplyMarkup{}

	btnIDText := "🇮🇩 Bahasa Indonesia"
	if currentLang == "id" {
		btnIDText = "✅ " + btnIDText
	}
	btnENText := "🇬🇧 English"
	if currentLang == "en" {
		btnENText = "✅ " + btnENText
	}

	btnID := menu.Data(btnIDText, "lang_set", "id")
	btnEN := menu.Data(btnENText, "lang_set", "en")
	btnBack := menu.Data("⬅️ Kembali ke Menu Utama", "main_menu")

	menu.Inline(menu.Row(btnID, btnEN), menu.Row(btnBack))
	return text, menu
}

func (h *Handler) buildEffortMenu(s domain.SessionManager) (string, *tele.ReplyMarkup) {
	currentEffort := s.GetEffort()
	if currentEffort == "" {
		currentEffort = "default"
	}

	text := fmt.Sprintf(`🎯 <b>Pilih Reasoning Effort</b>

Tingkat penalaran saat ini: <code>%s</code>

Pilih kedalaman penalaran model AI yang Anda inginkan:`,
		html.EscapeString(currentEffort),
	)

	menu := &tele.ReplyMarkup{}

	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	var row1 []tele.Btn
	for _, ef := range efforts[:3] {
		label := ef
		if s.GetEffort() == ef {
			label = "✅ " + label
		}
		row1 = append(row1, menu.Data(label, "effort_set", ef))
	}

	var row2 []tele.Btn
	for _, ef := range efforts[3:] {
		label := ef
		if s.GetEffort() == ef {
			label = "✅ " + label
		}
		row2 = append(row2, menu.Data(label, "effort_set", ef))
	}
	defaultLabel := "default"
	if s.GetEffort() == "" {
		defaultLabel = "✅ default"
	}
	row2 = append(row2, menu.Data(defaultLabel, "effort_set", "default"))

	btnBack := menu.Data("⬅️ Kembali ke Menu Model", "model_menu")

	menu.Inline(
		menu.Row(row1...),
		menu.Row(row2...),
		menu.Row(btnBack),
	)
	return text, menu
}

// HandleThinking displays interactive buttons or updates the verbose thinking setting.
func (h *Handler) HandleThinking(c tele.Context) error {
	args := strings.ToLower(strings.TrimSpace(c.Message().Payload))
	if args == "" {
		text, menu := h.buildThinkingMenu(h.getSession(c))
		return c.Send(text, menu, tele.ModeHTML)
	}

	if args == "on" || args == "1" || args == "enable" || args == "true" {
		h.setThinking(c, true)
		return c.Send("✅ <b>Verbose thinking diaktifkan.</b> Log proses berpikir AI akan dikirim ke Telegram.", tele.ModeHTML)
	}

	if args == "off" || args == "0" || args == "disable" || args == "false" {
		h.setThinking(c, false)
		return c.Send("✅ <b>Verbose thinking dinonaktifkan.</b>", tele.ModeHTML)
	}

	return c.Send("❌ Pilihan tidak valid. Gunakan <code>/thinking on</code> atau <code>/thinking off</code>.", tele.ModeHTML)
}

// HandleSetThinkingCallback processes verbose thinking toggle button clicks.
func (h *Handler) HandleSetThinkingCallback(c tele.Context) error {
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		enabled := cb.Data == "on"
		h.setThinking(c, enabled)
	}
	text, menu := h.buildThinkingMenu(h.getSession(c))
	return safeEdit(c, text, menu, tele.ModeHTML)
}

func (h *Handler) buildThinkingMenu(s domain.SessionManager) (string, *tele.ReplyMarkup) {
	status := "OFF"
	if s.IsThinkingEnabled() {
		status = "ON"
	}

	text := fmt.Sprintf(`🧠 <b>Pengaturan Verbose Thinking</b>

• <b>Status Saat Ini:</b> <b>%s</b>

Jika diaktifkan (ON), log penalaran (thinking block) model AI akan dikirim secara live ke Telegram selama proses respon berlangsung.`, status)

	menu := &tele.ReplyMarkup{}
	btnONText := "🟢 ON (Aktif)"
	if s.IsThinkingEnabled() {
		btnONText = "✅ " + btnONText
	}
	btnOFFText := "🔴 OFF (Nonaktif)"
	if !s.IsThinkingEnabled() {
		btnOFFText = "✅ " + btnOFFText
	}

	btnON := menu.Data(btnONText, "thinking_set", "on")
	btnOFF := menu.Data(btnOFFText, "thinking_set", "off")
	btnBack := menu.Data("⬅️ Kembali ke Menu", "main_menu")

	menu.Inline(menu.Row(btnON, btnOFF), menu.Row(btnBack))
	return text, menu
}

// HandleCancel terminates the active agent process.
func (h *Handler) HandleCancel(c tele.Context) error {
	runner := h.runnerFor(c)
	if !runner.IsRunning() {
		return c.Send("ℹ️ Tidak ada proses agent yang sedang berjalan.")
	}

	if runner.CancelCurrent() {
		return c.Send("🛑 <b>Proses agent berhasil dihentikan paksa.</b>", tele.ModeHTML)
	}

	return c.Send("❌ Gagal menghentikan proses agent.")
}

// HandlePrompt processes a regular text message through Antigravity CLI.
func (h *Handler) HandlePrompt(c tele.Context) error {
	prompt := strings.TrimSpace(c.Message().Text)
	if prompt == "" {
		return nil
	}

	// Live Steering by default: if an execution is active, steer it dynamically
	if h.runnerFor(c).IsRunning() {
		return h.handleSteer(c, prompt)
	}

	return h.executePrompt(c, prompt)
}

func (h *Handler) handleSteer(c tele.Context, prompt string) error {
	session := h.getSession(c)
	lang := session.GetLanguage()

	steerNotice := fmt.Sprintf("↪️ <b>Mengarahkan Ulang (Steering)...</b>\nMenghentikan langkah saat ini dan mengarahkan ke instruksi baru:\n<i>\"%s\"</i>", html.EscapeString(prompt))
	if lang == "en" {
		steerNotice = fmt.Sprintf("↪️ <b>Live Steering...</b>\nInterrupting active step and redirecting to new directive:\n<i>\"%s\"</i>", html.EscapeString(prompt))
	}
	_ = c.Send(steerNotice, tele.ModeHTML)

	// Cleanly abort the active process
	runner := h.runnerFor(c)
	runner.CancelCurrent()

	// Wait up to 4s for previous process group to teardown cleanly
	for i := 0; i < 20 && runner.IsRunning(); i++ {
		time.Sleep(200 * time.Millisecond)
	}

	if runner.IsRunning() {
		runner.CancelCurrent()
		time.Sleep(200 * time.Millisecond)
	}

	steeredPrompt := fmt.Sprintf("[ARAHAN BARU / STEER]: %s", prompt)
	return h.executePrompt(c, steeredPrompt)
}

// HandleUserChoiceCallback handles clicks on dynamically generated confirmation/choice buttons.
func (h *Handler) HandleUserChoiceCallback(c tele.Context) error {
	s := h.getSession(c)
	_ = c.Respond()
	if cb := c.Callback(); cb != nil && cb.Data != "" {
		choiceID := cb.Data
		val, ok := h.choiceCache.Load(choiceID)
		if !ok {
			return c.Send("⚠️ Pilihan telah kadaluarsa atau tidak valid.")
		}
		choiceText := val.(choiceEntry).text
		lang := s.GetLanguage()

		// Visually update the message: show chosen option and remove buttons
		if cb.Message != nil {
			origText := cb.Message.Text
			updatedHTML := MarkdownToTelegramHTML(origText) + "\n\n" + msgChoiceSelected(lang, choiceText)
			_ = safeEdit(c, updatedHTML, tele.ModeHTML)
		}

		return h.executePrompt(c, choiceText)
	}
	return nil
}

// getSession returns the settings of the forum topic c belongs to (the main
// session outside forum topics). A reply chain in an ordinary group is not a
// topic: Telegram gives it a thread id too, but it shares the chat's session.
func (h *Handler) getSession(c tele.Context) domain.SessionManager {
	if c == nil || c.Chat() == nil {
		return h.session
	}
	return h.session.ForTopic(c.Chat().ID, topicThread(c))
}

// setLanguage changes the interface language for the whole bot and this topic.
func (h *Handler) setLanguage(c tele.Context, lang string) {
	h.session.SetLanguage(lang)
	if s := h.getSession(c); s != h.session {
		s.SetLanguage(lang)
	}
}

// setThinking turns verbose thinking on or off for the whole bot and this topic.
func (h *Handler) setThinking(c tele.Context, on bool) {
	h.session.SetThinkingEnabled(on)
	if s := h.getSession(c); s != h.session {
		s.SetThinkingEnabled(on)
	}
}

// choiceEntry is the text behind a choice button, kept for a day.
type choiceEntry struct {
	text string
	at   time.Time
}

const choiceTTL = 24 * time.Hour

// forgetOldChoices drops choice buttons older than choiceTTL, so the cache does
// not grow with every answer that had buttons.
func (h *Handler) forgetOldChoices() {
	h.choiceCache.Range(func(k, v interface{}) bool {
		if e, ok := v.(choiceEntry); !ok || time.Since(e.at) > choiceTTL {
			h.choiceCache.Delete(k)
		}
		return true
	})
}

func (h *Handler) buildChoiceMenu(buttons []string) *tele.ReplyMarkup {
	if len(buttons) == 0 {
		return nil
	}
	h.forgetOldChoices()
	menu := &tele.ReplyMarkup{}
	var rows []tele.Row
	var rowBtns []tele.Btn
	batch := h.choiceSeq.Add(1)
	for idx, btnText := range buttons {
		choiceID := fmt.Sprintf("ch_%d_%d", batch, idx)
		h.choiceCache.Store(choiceID, choiceEntry{text: btnText, at: time.Now()})
		btn := menu.Data(btnText, "user_choice", choiceID)
		rowBtns = append(rowBtns, btn)
		if len(rowBtns) == 2 {
			rows = append(rows, menu.Row(rowBtns...))
			rowBtns = nil
		}
	}
	if len(rowBtns) > 0 {
		rows = append(rows, menu.Row(rowBtns...))
	}
	menu.Inline(rows...)
	return menu
}

func (h *Handler) executePrompt(c tele.Context, prompt string) error {
	session := h.getSession(c)
	lang := session.GetLanguage()
	sender := c.Sender()
	if sender != nil {
		session.SetLastUserID(sender.ID)
	}

	runner := h.runnerFor(c)
	if runner.IsRunning() {
		if lang == "en" {
			return c.Send("⚠️ Agent is already processing a request. Use /stop to cancel it.")
		}
		return c.Send("⚠️ Agent sedang memproses permintaan sebelumnya. Gunakan /stop jika ingin membatalkannya.")
	}

	// 1. Fast ACK: Send immediate reply to acknowledge receipt
	ackMsg, _ := c.Bot().Send(c.Recipient(), msgFastAck(lang), withThread(topicThread(c), tele.ModeHTML)...)
	tracker := newLiveTracker(c.Bot(), c.Recipient(), ackMsg, lang)

	// Journal in-flight active turn in embedded bolt store to recover if service restarts mid-stream
	if h.store != nil && ackMsg != nil && c.Chat() != nil {
		threadID := topicThread(c)
		started, _ := h.store.StartActiveTurn(storage.ActiveTurn{
			ChatID:         c.Chat().ID,
			ThreadID:       threadID,
			MessageID:      ackMsg.ID,
			ConversationID: session.GetConversationID(),
			Prompt:         prompt,
			StartedAt:      time.Now(),
		})
		if started {
			chatID := c.Chat().ID
			defer func() {
				_ = h.store.ClearActiveTurnFor(chatID, threadID)
			}()
		}
	}

	// 2. Start continuous periodic typing indicator ticker
	stopTyping := make(chan struct{})
	go h.startTypingTicker(c, stopTyping)
	defer close(stopTyping)

	var questionOptions []string
	var deniedActions []string

	opts := domain.PromptOptions{
		Agent:           h.agentName(c),
		Prompt:          prompt,
		ContinueSession: session.ShouldContinue(),
		ConversationID:  session.GetConversationID(),
		Workspace:       session.GetWorkspace(),
		Mode:            session.GetMode(),
		Model:           session.GetModel(),
		Effort:          session.GetEffort(),
		VerboseThinking: session.IsThinkingEnabled(),
		OnConversation: func(convID string) {
			session.SetConversationID(convID)
		},
		OnToolEvent: func(event domain.ToolEvent) {
			tracker.RecordTool(event)
		},
		OnRiskyCommand: func(cmd, reason string) {
			h.notifyRiskyCommand(c, cmd, reason, lang)
		},
		OnPermission: func(ctx context.Context, req domain.PermissionRequest) string {
			return h.askPermission(ctx, c, lang, req)
		},
		OnDeniedActions: func(actions []string) {
			deniedActions = append(deniedActions, actions...)
		},
		OnQuestion: func(question string, options []string, isMulti bool) {
			questionOptions = options
		},
		OnFileEdit: func(toolName, targetFile, diff string) {
			// Tracked live via OnToolEvent
		},
		OnThinking: func(thinking string) {
			tracker.RecordThinking(thinking)
		},
		OnTextDelta: func(delta string) {
			tracker.RecordDelta(delta)
		},
	}

	startTime := time.Now()
	output, err := runner.Execute(context.Background(), opts)
	elapsed := time.Since(startTime).Round(time.Millisecond)

	if err != nil {
		if errors.Is(err, domain.ErrExecutionCancelled) {
			cancelMsg := "🛑 Permintaan dibatalkan."
			if lang == "en" {
				cancelMsg = "🛑 Request cancelled."
			}
			return tracker.OverwriteError(c, cancelMsg)
		}
		if errors.Is(err, domain.ErrAgentBusy) {
			if lang == "en" {
				return tracker.OverwriteNotice(c, "⚠️ Agent is already processing a request. Use /stop to cancel it.")
			}
			return tracker.OverwriteNotice(c, "⚠️ Agent sedang memproses permintaan sebelumnya. Gunakan /stop jika ingin membatalkannya.")
		}
		if errors.Is(err, domain.ErrTooManyTurns) {
			return tracker.OverwriteNotice(c, msgTooManyTurns(lang))
		}
		var blocked *domain.BlockedCommandError
		if errors.As(err, &blocked) {
			return tracker.OverwriteNotice(c, msgCommandBlocked(lang, blocked.Command, blocked.Reason))
		}
		return tracker.OverwriteError(c, err.Error())
	}

	// Mark session as continuous after successful turn
	session.SetContinue(true)

	// Extract interactive confirmation/choice buttons from output
	cleanOutput, buttons := ExtractInteractiveButtons(output)
	if len(buttons) == 0 && len(questionOptions) > 0 {
		buttons = questionOptions
	}
	if len(deniedActions) > 0 {
		cleanOutput = fmt.Sprintf("%s\n\n%s", cleanOutput, msgDeniedActions(lang, deniedActions))
	}
	cleanOutput = fmt.Sprintf("%s\n\n%s", cleanOutput, msgElapsedFooter(lang, elapsed))

	menu := h.buildChoiceMenu(buttons)

	// Interactive Plan Approval: detect plan proposals and append execution/revision buttons
	if isPlanResponse(session.GetMode(), output) {
		menu = h.attachPlanApprovalButtons(menu, lang)
	}

	// GitOps on-the-go: if uncommitted changes exist in workspace, attach GitOps buttons
	menu = h.attachGitOpsButtons(menu, h.workspaceFor(session), lang)

	// Voice OUT: attach Edge-TTS audio playback button
	menu = attachTTSButton(menu, lang)

	_ = tracker.OverwriteFinal(c, cleanOutput, menu)

	// Update last delivered step index from transcript to prevent redundant redelivery
	if convID := session.GetConversationID(); convID != "" {
		if resp, err := agent.GetLatestAssistantResponse(convID); err == nil && resp != nil {
			session.SetLastDeliveredStepIndex(resp.StepIndex)
		}
	}

	return nil
}

func (h *Handler) startTypingTicker(c tele.Context, stopChan <-chan struct{}) {
	_ = c.Notify(tele.Typing)
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			_ = c.Notify(tele.Typing)
		case <-stopChan:
			return
		}
	}
}

// HandleTurnResumeCallback handles user clicking "▶️ Lanjutkan Instruksi Ini".
func (h *Handler) HandleTurnResumeCallback(c tele.Context) error {
	_ = c.Respond(&tele.CallbackResponse{Text: "Melanjutkan instruksi..."})
	session := h.getSession(c)
	session.SetContinue(true)
	return h.executePrompt(c, "Lanjutkan instruksi sebelumnya yang sempat terhenti karena restart.")
}

// workspaceFor returns the session's workspace, or the configured default.
func (h *Handler) workspaceFor(s domain.SessionManager) string {
	if s != nil {
		if ws := s.GetWorkspace(); ws != "" {
			return ws
		}
	}
	if h.settings.DefaultWorkspace != "" {
		return h.settings.DefaultWorkspace
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "."
}

// topicKey identifies a forum topic the same way sessions do; "" is the main chat.
func topicKey(c tele.Context) string {
	if c == nil || c.Chat() == nil {
		return ""
	}
	threadID := topicThread(c)
	if threadID == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", c.Chat().ID, threadID)
}

// runnerFor returns the runner for the topic a message came from, so topics
// run their turns side by side instead of waiting on one global runner.
func (h *Handler) runnerFor(c tele.Context) domain.AgentRunner {
	if tr, ok := h.runner.(domain.TopicRunners); ok {
		return tr.ForTopic(topicKey(c))
	}
	return h.runner
}
