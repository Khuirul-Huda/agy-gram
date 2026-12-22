package bot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveInsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	inside := filepath.Join(ws, "out", "report.txt")
	_ = os.MkdirAll(filepath.Dir(inside), 0755)
	_ = os.WriteFile(inside, []byte("ok"), 0644)

	secret := filepath.Join(outside, "secret.txt")
	_ = os.WriteFile(secret, []byte("no"), 0644)

	link := filepath.Join(ws, "sneaky.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}

	if _, err := resolveInsideWorkspace(ws, inside); err != nil {
		t.Errorf("file inside workspace should be allowed: %v", err)
	}
	if _, err := resolveInsideWorkspace(ws, "out/report.txt"); err != nil {
		t.Errorf("relative path inside workspace should be allowed: %v", err)
	}
	for _, bad := range []string{secret, link, filepath.Join(ws, "..", filepath.Base(outside), "secret.txt"), "/etc/passwd", ""} {
		if _, err := resolveInsideWorkspace(ws, bad); err == nil {
			t.Errorf("expected %q to be refused", bad)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("halo 👋🏽 dunia", 6, "…"); got != "halo 👋…" {
		t.Errorf("unexpected %q", got)
	}
	if got := truncateRunes("short", 10, "…"); got != "short" {
		t.Errorf("unexpected %q", got)
	}
}
