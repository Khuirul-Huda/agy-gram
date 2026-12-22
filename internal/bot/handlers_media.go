package bot

import (
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	tele "gopkg.in/telebot.v3"
)

// HandlePhoto handles incoming photo uploads by downloading to workspace and triggering AGY analysis.
func (h *Handler) HandlePhoto(c tele.Context) error {
	photo := c.Message().Photo
	if photo == nil {
		return nil
	}

	caption := strings.TrimSpace(c.Message().Caption)
	if caption == "" {
		caption = "Tolong analisis dan jelaskan gambar/screenshot ini secara detail."
	}

	ws := h.workspaceFor(h.getSession(c))

	// Download file from Telegram
	rc, err := c.Bot().File(&photo.File)
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal mengunduh foto dari Telegram: %v", err))
	}
	defer rc.Close()

	out, destPath, err := createUpload(ws, fmt.Sprintf("photo_%d.jpg", time.Now().Unix()))
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal menyimpan file: %v", err))
	}
	defer out.Close()

	if _, err := io.Copy(out, rc); err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal menulis file: %v", err))
	}

	prompt := fmt.Sprintf("%s\n\n[File Gambar Terlampir]: %s", caption, destPath)
	_ = c.Send(fmt.Sprintf("📸 Foto berhasil diterima & disimpan di <code>%s</code>. Memulai analisis...", html.EscapeString(destPath)), tele.ModeHTML)

	return h.executePrompt(c, prompt)
}

// HandleDocument handles incoming document/file uploads.
func (h *Handler) HandleDocument(c tele.Context) error {
	doc := c.Message().Document
	if doc == nil {
		return nil
	}

	caption := strings.TrimSpace(c.Message().Caption)
	if caption == "" {
		caption = fmt.Sprintf("Analisis dokumen/kode berikut: %s", doc.FileName)
	}

	ws := h.workspaceFor(h.getSession(c))

	rc, err := c.Bot().File(&doc.File)
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal mengunduh dokumen dari Telegram: %v", err))
	}
	defer rc.Close()

	// The file name comes from whoever sent the file (a forwarded file keeps
	// its sender's name), so it never picks the folder.
	out, destPath, err := createUpload(ws, doc.FileName)
	if err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal menyimpan file dokumen: %v", err))
	}
	defer out.Close()

	if _, err := io.Copy(out, rc); err != nil {
		return c.Send(fmt.Sprintf("❌ Gagal menulis dokumen: %v", err))
	}

	prompt := fmt.Sprintf("%s\n\n[File Dokumen Terlampir]: %s", caption, destPath)
	_ = c.Send(fmt.Sprintf("📄 Dokumen <code>%s</code> berhasil disimpan. Memproses...", html.EscapeString(filepath.Base(destPath))), tele.ModeHTML)

	return h.executePrompt(c, prompt)
}

// uploadName turns a sender's file name into a plain name inside uploads/.
func uploadName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimLeft(name, ".")
	if name == "" || name == "/" {
		name = fmt.Sprintf("file_%d", time.Now().Unix())
	}
	return name
}

// createUpload creates a new file in the workspace's uploads folder. It never
// leaves the workspace (uploads/ must not be a link out of it) and never
// overwrites or follows an existing file: a taken name gets a number.
func createUpload(ws, name string) (*os.File, string, error) {
	dir := filepath.Join(ws, "uploads")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, "", err
	}
	realDir, err := resolveInsideWorkspace(ws, "uploads")
	if err != nil {
		return nil, "", err
	}
	name = uploadName(name)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 0; i < 100; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s_%d%s", base, i, ext)
		}
		path := filepath.Join(realDir, candidate)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err == nil {
			return f, path, nil
		}
		if !os.IsExist(err) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("too many files named %s", name)
}

// HandleFileDownloadCallback sends a modified/generated file directly to Telegram chat.
func (h *Handler) HandleFileDownloadCallback(c tele.Context) error {
	_ = c.Respond()
	cb := c.Callback()
	if cb == nil || cb.Data == "" {
		return nil
	}

	ws := h.workspaceFor(h.getSession(c))
	filePath, err := resolveInsideWorkspace(ws, cb.Data)
	if err != nil {
		return c.Send(fmt.Sprintf("⛔ File di luar workspace aktif tidak bisa diunduh: <code>%s</code>", html.EscapeString(cb.Data)), tele.ModeHTML)
	}
	if info, statErr := os.Stat(filePath); statErr != nil || info.IsDir() {
		return c.Send(fmt.Sprintf("❌ File tidak ditemukan: <code>%s</code>", html.EscapeString(cb.Data)), tele.ModeHTML)
	}

	doc := &tele.Document{
		File:     tele.FromDisk(filePath),
		FileName: filepath.Base(filePath),
		Caption:  fmt.Sprintf("📥 Unduhan file: <code>%s</code>", filepath.Base(filePath)),
	}

	return c.Send(doc, tele.ModeHTML)
}

var errOutsideWorkspace = errors.New("path is outside the active workspace")

// resolveInsideWorkspace resolves symlinks in both paths and only accepts a target
// that sits inside the workspace, so a callback cannot ask for /etc/shadow or ~/.ssh.
func resolveInsideWorkspace(workspace, target string) (string, error) {
	if workspace == "" || target == "" {
		return "", errOutsideWorkspace
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(workspace, target)
	}
	wsReal, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", err
	}
	targetReal, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(wsReal, targetReal)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errOutsideWorkspace
	}
	return targetReal, nil
}
