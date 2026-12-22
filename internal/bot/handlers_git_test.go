package bot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tele "gopkg.in/telebot.v3"
)

func TestGetGitDiff_NotGitRepo(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "not_git_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	diff, hasChanges, err := getGitDiff(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hasChanges || diff != "" {
		t.Errorf("expected no changes for non-git directory")
	}
}

func TestGetGitDiff_CleanAndDirty(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "git_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	_ = exec.Command("git", "-C", tmpDir, "init").Run()
	_ = exec.Command("git", "-C", tmpDir, "config", "user.email", "test@example.com").Run()
	_ = exec.Command("git", "-C", tmpDir, "config", "user.name", "Tester").Run()

	filePath := filepath.Join(tmpDir, "hello.txt")
	_ = os.WriteFile(filePath, []byte("line 1\n"), 0644)
	_ = exec.Command("git", "-C", tmpDir, "add", ".").Run()
	_ = exec.Command("git", "-C", tmpDir, "commit", "-m", "init").Run()

	// Clean worktree
	_, hasChanges, _ := getGitDiff(tmpDir)
	if hasChanges {
		t.Errorf("expected no changes after commit")
	}

	// Dirty worktree
	_ = os.WriteFile(filePath, []byte("line 1\nline 2\n"), 0644)
	diff, hasChanges, _ := getGitDiff(tmpDir)
	if !hasChanges {
		t.Errorf("expected hasChanges = true after file edit")
	}
	if len(diff) == 0 {
		t.Errorf("expected non-empty diff")
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Tester"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0644)
	_ = exec.Command("git", "-C", dir, "add", ".").Run()
	_ = exec.Command("git", "-C", dir, "commit", "-qm", "init").Run()
	return dir
}

func TestUndoPreviewListsUntrackedFiles(t *testing.T) {
	dir := initRepo(t)

	if _, has := undoPreview(dir); has {
		t.Fatal("expected nothing to undo in a clean repo")
	}

	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "scratch.log"), []byte("x"), 0644)

	preview, has := undoPreview(dir)
	if !has {
		t.Fatal("expected changes to undo")
	}
	if !strings.Contains(preview, "a.txt") || !strings.Contains(preview, "Would remove scratch.log") {
		t.Errorf("preview should list the modified file and what git clean would delete, got:\n%s", preview)
	}
	if _, err := os.Stat(filepath.Join(dir, "scratch.log")); err != nil {
		t.Error("preview must not delete anything")
	}
}

func TestCommitsAhead(t *testing.T) {
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	dir := initRepo(t)
	if commitsAhead(dir) != 0 {
		t.Error("no upstream should report 0")
	}
	_ = exec.Command("git", "-C", dir, "remote", "add", "origin", remote).Run()
	if out, err := exec.Command("git", "-C", dir, "push", "-qu", "origin", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("push: %v %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0644)
	_ = exec.Command("git", "-C", dir, "add", ".").Run()
	_ = exec.Command("git", "-C", dir, "commit", "-qm", "second").Run()

	if got := commitsAhead(dir); got != 1 {
		t.Errorf("expected 1 commit ahead, got %d", got)
	}
}

func TestUndoConfirmOnlyDiscardsWhatWasShown(t *testing.T) {
	dir := initRepo(t)
	h, _ := newAgentHandler()
	h.Configure(Settings{DefaultWorkspace: dir})
	b := offlineBot(t)
	press := func(data string) tele.Context {
		return b.NewContext(tele.Update{Callback: &tele.Callback{ID: "1", Unique: "git_undo_confirm", Data: data,
			Message: &tele.Message{ID: 1, Chat: &tele.Chat{ID: 1}}}})
	}

	_ = os.WriteFile(filepath.Join(dir, "shown.log"), []byte("x"), 0644)
	shown, _ := undoPreview(dir)
	// The agent writes another file after the preview was shown.
	_ = os.WriteFile(filepath.Join(dir, "new-work.go"), []byte("x"), 0644)

	_ = h.HandleGitUndoConfirmCallback(press(previewHash(shown)))
	if _, err := os.Stat(filepath.Join(dir, "new-work.go")); err != nil {
		t.Fatal("a file the user never saw was deleted")
	}

	current, _ := undoPreview(dir)
	_ = h.HandleGitUndoConfirmCallback(press(previewHash(current)))
	if _, err := os.Stat(filepath.Join(dir, "new-work.go")); err == nil {
		t.Fatal("confirming the current preview should discard it")
	}
}
