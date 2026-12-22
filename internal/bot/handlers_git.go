package bot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tele "gopkg.in/telebot.v3"
)

const agentCommitPrompt = "Tolong analisis uncommitted git diff saat ini, buat commit message yang deskriptif dan profesional, lalu lakukan git commit. Jangan lakukan git push."

// HandleDiff displays uncommitted changes in the current workspace.
func (h *Handler) HandleDiff(c tele.Context) error {
	ws := h.workspaceFor(h.getSession(c))

	diffOutput, hasChanges, err := getGitDiff(ws)
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal memeriksa git: <code>%s</code>", html.EscapeString(err.Error())), tele.ModeHTML)
	}

	if !hasChanges {
		return c.Send("✅ Tidak ada perubahan uncommitted di workspace ini.")
	}

	diffOutput = truncateRunes(diffOutput, 3500, "\n...(diff dipotong karena panjang)...")

	msg := fmt.Sprintf("📝 <b>Git Diff (Workspace: <code>%s</code>):</b>\n<pre><code class=\"language-diff\">%s</code></pre>",
		html.EscapeString(ws), html.EscapeString(diffOutput))

	menu := &tele.ReplyMarkup{}
	btnCommit := menu.Data("💾 Commit", "git_commit")
	btnUndo := menu.Data("⏪ Undo Perubahan", "git_undo")
	menu.Inline(menu.Row(btnCommit, btnUndo))

	return c.Send(msg, menu, tele.ModeHTML)
}

// HandleCommit commits changes with an optional message, or lets the agent write the message.
// It never pushes: pushing is a separate button that shows what will be pushed first.
func (h *Handler) HandleCommit(c tele.Context) error {
	msg := strings.TrimSpace(c.Message().Payload)
	if msg == "" {
		return h.executePrompt(c, agentCommitPrompt)
	}

	ws := h.workspaceFor(h.getSession(c))

	addCmd := exec.Command("git", "-C", ws, "add", "-A")
	if out, err := addCmd.CombinedOutput(); err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal git add: %s", html.EscapeString(string(out))), tele.ModeHTML)
	}

	commitCmd := exec.Command("git", "-C", ws, "commit", "-m", msg)
	commitOut, err := commitCmd.CombinedOutput()
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal git commit: %s", html.EscapeString(string(commitOut))), tele.ModeHTML)
	}

	res := fmt.Sprintf("✅ <b>Git Commit Berhasil:</b>\n<pre><code>%s</code></pre>", html.EscapeString(string(commitOut)))
	menu := h.attachPushButton(nil, ws, h.getSession(c).GetLanguage())
	if menu != nil {
		return c.Send(res, menu, tele.ModeHTML)
	}
	return c.Send(res, tele.ModeHTML)
}

// HandleUndo shows what would be discarded and asks for confirmation first.
func (h *Handler) HandleUndo(c tele.Context) error {
	ws := h.workspaceFor(h.getSession(c))
	lang := h.getSession(c).GetLanguage()

	preview, hasChanges := undoPreview(ws)
	if !hasChanges {
		if lang == "en" {
			return c.Send("✅ Nothing to undo in this workspace.")
		}
		return c.Send("✅ Tidak ada perubahan untuk dibatalkan di workspace ini.")
	}

	title := "⚠️ <b>Yakin batalkan semua perubahan?</b>\nIni menjalankan <code>git restore .</code> dan <code>git clean -fd</code>. File untracked di bawah ini akan terhapus permanen."
	yes, no := "⏪ Ya, batalkan", "✖️ Jangan"
	if lang == "en" {
		title = "⚠️ <b>Discard all changes?</b>\nThis runs <code>git restore .</code> and <code>git clean -fd</code>. The untracked files below are deleted for good."
		yes, no = "⏪ Yes, discard", "✖️ Keep them"
	}

	msg := fmt.Sprintf("%s\n<b>Workspace:</b> <code>%s</code>\n<pre><code>%s</code></pre>",
		title, html.EscapeString(ws), html.EscapeString(truncateRunes(preview, 3000, "\n...")))

	menu := &tele.ReplyMarkup{}
	// The button carries a fingerprint of what was shown, so a press after the
	// workspace changed (the agent wrote more files) does not delete unseen files.
	menu.Inline(menu.Row(menu.Data(yes, "git_undo_confirm", previewHash(preview)), menu.Data(no, "main_menu")))
	return c.Send(msg, menu, tele.ModeHTML)
}

func previewHash(preview string) string {
	sum := sha256.Sum256([]byte(preview))
	return hex.EncodeToString(sum[:6])
}

// HandleGitUndoConfirmCallback discards all uncommitted modifications after confirmation.
func (h *Handler) HandleGitUndoConfirmCallback(c tele.Context) error {
	ws := h.workspaceFor(h.getSession(c))
	if h.runnerFor(c).IsRunning() {
		return c.Respond(&tele.CallbackResponse{Text: "Stop the running turn first (/stop).", ShowAlert: true})
	}
	preview, _ := undoPreview(ws)
	if cb := c.Callback(); cb == nil || cb.Data != previewHash(preview) {
		// What would be discarded is not what was shown: show it again.
		_ = c.Respond(&tele.CallbackResponse{Text: "The changes are different now. Check them again."})
		return h.HandleUndo(c)
	}
	_ = c.Respond(&tele.CallbackResponse{Text: "Membatalkan perubahan..."})

	restoreCmd := exec.Command("git", "-C", ws, "restore", ".")
	_ = restoreCmd.Run()

	cleanCmd := exec.Command("git", "-C", ws, "clean", "-fd")
	cleanOut, err := cleanCmd.CombinedOutput()
	if err != nil {
		return safeEdit(c, fmt.Sprintf("❌ Gagal revert: %s", html.EscapeString(string(cleanOut))), tele.ModeHTML)
	}

	return safeEdit(c, "⏪ <b>Semua perubahan uncommitted berhasil dibatalkan.</b>", tele.ModeHTML)
}

// HandleGitPushCallback pushes the current branch after the user saw what is ahead.
func (h *Handler) HandleGitPushCallback(c tele.Context) error {
	_ = c.Respond(&tele.CallbackResponse{Text: "Push..."})
	ws := h.workspaceFor(h.getSession(c))

	// No terminal to answer a credential prompt, and a hung push should end.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pushCmd := exec.CommandContext(ctx, "git", "-C", ws, "push")
	pushCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := pushCmd.CombinedOutput()
	if err != nil {
		return c.Send(fmt.Sprintf("❌ <b>Git push gagal:</b>\n<pre><code>%s</code></pre>", html.EscapeString(string(out))), tele.ModeHTML)
	}
	return c.Send(fmt.Sprintf("🚀 <b>Git Push Berhasil:</b>\n<pre><code>%s</code></pre>", html.EscapeString(string(out))), tele.ModeHTML)
}

// HandleGitDiffCallback triggers HandleDiff from inline buttons.
func (h *Handler) HandleGitDiffCallback(c tele.Context) error {
	_ = c.Respond()
	return h.HandleDiff(c)
}

// HandleGitCommitCallback asks the agent to commit (without pushing).
func (h *Handler) HandleGitCommitCallback(c tele.Context) error {
	_ = c.Respond(&tele.CallbackResponse{Text: "Memproses commit..."})
	return h.executePrompt(c, agentCommitPrompt)
}

// HandleGitUndoCallback handles the undo inline button.
func (h *Handler) HandleGitUndoCallback(c tele.Context) error {
	_ = c.Respond()
	return h.HandleUndo(c)
}

// attachGitOpsButtons appends GitOps action buttons if the workspace has uncommitted
// changes, and a Push button when local commits are ahead of the upstream.
func (h *Handler) attachGitOpsButtons(menu *tele.ReplyMarkup, ws string, lang string) *tele.ReplyMarkup {
	_, hasChanges, err := getGitDiff(ws)
	if err != nil || !hasChanges {
		return h.attachPushButton(menu, ws, lang)
	}

	diffLabel := "🔍 Lihat Git Diff"
	commitLabel := "💾 Auto Commit"
	undoLabel := "⏪ Undo Perubahan"
	if lang == "en" {
		diffLabel = "🔍 View Git Diff"
		commitLabel = "💾 Auto Commit"
		undoLabel = "⏪ Undo Changes"
	}

	menu = appendInlineRows(menu,
		[]tele.Btn{{Text: diffLabel, Unique: "git_diff"}, {Text: commitLabel, Unique: "git_commit"}},
		[]tele.Btn{{Text: undoLabel, Unique: "git_undo"}},
	)
	return h.attachPushButton(menu, ws, lang)
}

// attachPushButton adds "Push (N commits)" when the branch is ahead of its upstream.
func (h *Handler) attachPushButton(menu *tele.ReplyMarkup, ws string, lang string) *tele.ReplyMarkup {
	ahead := commitsAhead(ws)
	if ahead <= 0 {
		return menu
	}
	label := fmt.Sprintf("🚀 Push (%d commit)", ahead)
	if lang == "en" {
		label = fmt.Sprintf("🚀 Push (%d commits)", ahead)
	}
	return appendInlineRows(menu, []tele.Btn{{Text: label, Unique: "git_push"}})
}

// appendInlineRows adds rows of callback buttons to an existing (possibly nil) markup.
func appendInlineRows(menu *tele.ReplyMarkup, rows ...[]tele.Btn) *tele.ReplyMarkup {
	if menu == nil {
		menu = &tele.ReplyMarkup{}
	}
	for _, row := range rows {
		var inline []tele.InlineButton
		for _, b := range row {
			if ib := b.Inline(); ib != nil {
				inline = append(inline, *ib)
			}
		}
		if len(inline) > 0 {
			menu.InlineKeyboard = append(menu.InlineKeyboard, inline)
		}
	}
	return menu
}

func commitsAhead(ws string) int {
	out, err := exec.Command("git", "-C", ws, "rev-list", "--count", "@{u}..HEAD").Output()
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0
	}
	return n
}

// undoPreview lists modified files and the untracked files git clean would delete.
func undoPreview(ws string) (string, bool) {
	status, err := exec.Command("git", "-C", ws, "status", "--short").Output()
	if err != nil || len(bytes.TrimSpace(status)) == 0 {
		return "", false
	}
	var sb strings.Builder
	sb.WriteString(strings.TrimSpace(string(status)))
	if clean, err := exec.Command("git", "-C", ws, "clean", "-nd").Output(); err == nil && len(bytes.TrimSpace(clean)) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString(strings.TrimSpace(string(clean)))
	}
	return sb.String(), true
}

func getGitDiff(ws string) (string, bool, error) {
	cmdRoot := exec.Command("git", "-C", ws, "rev-parse", "--is-inside-work-tree")
	if err := cmdRoot.Run(); err != nil {
		return "", false, nil // Not a git repo
	}

	cmdStatus := exec.Command("git", "-C", ws, "status", "--porcelain")
	statusOut, err := cmdStatus.Output()
	if err != nil || len(bytes.TrimSpace(statusOut)) == 0 {
		return "", false, nil // Clean working tree
	}

	cmdDiff := exec.Command("git", "-C", ws, "diff", "--stat")
	statOut, _ := cmdDiff.Output()

	cmdFullDiff := exec.Command("git", "-C", ws, "diff")
	fullDiff, _ := cmdFullDiff.Output()

	combined := fmt.Sprintf("%s\n\n%s", strings.TrimSpace(string(statOut)), strings.TrimSpace(string(fullDiff)))
	return strings.TrimSpace(combined), true, nil
}
