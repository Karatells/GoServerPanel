package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTraversalAndSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	_ = os.MkdirAll(root, 0o755)
	_ = os.MkdirAll(outside, 0o755)
	_ = os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o644)
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	m := New([]string{root})

	if err := m.Write(filepath.Join(root, "a.txt"), "hello"); err != nil {
		t.Fatal(err)
	}
	if s, err := m.Read(filepath.Join(root, "a.txt")); err != nil || s != "hello" {
		t.Fatalf("read: %q %v", s, err)
	}
	for _, p := range []string{
		filepath.Join(root, "..", "outside", "secret"),
		filepath.Join(root, "link", "secret"),
		filepath.Join(root, "link", "new"),
		"relative/path",
		"/etc/passwd",
	} {
		if _, err := m.Read(p); err == nil {
			t.Errorf("read %q must be denied", p)
		}
		if err := m.Write(p, "x"); err == nil {
			t.Errorf("write %q must be denied", p)
		}
	}
	if err := m.Delete(root); err == nil {
		t.Error("deleting the root must be denied")
	}
	if err := m.Upload(root, "../evil", nil); err == nil {
		t.Error("upload with traversal name must be denied")
	}
}

func TestSymlinks(t *testing.T) {
	base := t.TempDir()
	root, out := filepath.Join(base, "www"), filepath.Join(base, "outside")
	for _, d := range []string{root, out, filepath.Join(root, "storage")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := New([]string{root})
	root = m.Roots[0]

	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(out, "new.txt"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(dangling, "x"); err == nil {
		t.Error("write through dangling symlink must fail")
	}
	if _, err := os.Stat(filepath.Join(out, "new.txt")); err == nil {
		t.Error("file created outside of roots")
	}
	if err := m.Delete(dangling); err != nil {
		t.Errorf("delete dangling symlink: %v", err)
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "storage"), link); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); err == nil {
		t.Error("link must be removed")
	}
	if _, err := os.Stat(filepath.Join(root, "storage")); err != nil {
		t.Error("link target must survive")
	}
	if err := m.Delete(root); err == nil {
		t.Error("root must not be removable")
	}
}
