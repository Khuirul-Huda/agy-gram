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

func TestCreateUploadStaysInUploads(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"../../.bashrc", "../.git/hooks/pre-commit", "..", ".env", `..\..\evil.bat`, ""} {
		f, path, err := createUpload(ws, name)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		f.Close()
		if filepath.Dir(path) != filepath.Join(mustReal(t, ws), "uploads") {
			t.Errorf("%q was written to %s", name, path)
		}
	}
	// A taken name gets a number instead of overwriting.
	f1, p1, _ := createUpload(ws, "notes.txt")
	f1.Close()
	f2, p2, _ := createUpload(ws, "notes.txt")
	f2.Close()
	if p1 == p2 {
		t.Error("an upload overwrote an existing file")
	}
	// uploads/ pointing out of the workspace is refused.
	ws2 := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(ws2, "uploads")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := createUpload(ws2, "x.txt"); err == nil {
		t.Error("uploads/ is a link out of the workspace; the upload must be refused")
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
