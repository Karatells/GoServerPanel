package nginx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraft(t *testing.T) {
	m, dir := fakeManager(t)
	m.Run.DryRun = true
	m.HistoryDir = filepath.Join(dir, "data", "history")
	ctx := context.Background()
	main := filepath.Join(dir, "conf", "nginx.conf")
	orig, _ := os.ReadFile(main)
	next := string(orig) + "# x\n"
	if err := m.DraftPut("u", "nginx.conf", next); err != nil {
		t.Fatal(err)
	}
	if err := m.DraftPut("u", "conf.d/a.conf", "gzip on;\n"); err != nil {
		t.Fatal(err)
	}
	if err := m.DraftPut("u", "../etc/passwd", "x;"); err == nil {
		t.Fatal("чужой путь")
	}
	if d, c := m.DraftDiff(); len(d) != 2 || len(c) != 0 {
		t.Fatal(d, c)
	}
	if got, _ := os.ReadFile(main); string(got) != string(orig) {
		t.Fatal("черновик не должен менять файлы")
	}
	if _, err := m.ApplyDraft(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(main); string(got) != next || len(m.Draft().Files) != 0 {
		t.Fatal("не применилось")
	}
	// конфликт: файл поменяли за спиной
	if err := m.DraftPut("u", "nginx.conf", next+"# y\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ApplyDraft(ctx, false); err == nil || !strings.Contains(err.Error(), "изменили") {
		t.Fatal(err)
	}
	if err := m.DraftDrop(""); err != nil || len(m.Draft().Files) != 0 {
		t.Fatal(err)
	}
}

func TestCompareAndRestoreFile(t *testing.T) {
	m, dir := fakeManager(t)
	m.Run.DryRun = true
	m.HistoryDir = filepath.Join(dir, "data", "history")
	ctx := context.Background()
	m.Snapshot()
	for _, c := range []string{"gzip on;\n", "gzip off;\n"} {
		if _, err := m.WriteConf(ctx, "conf.d/a.conf", c, false); err != nil {
			t.Fatal(err)
		}
	}
	all := m.Revisions()
	d, err := m.Compare(all[1].ID, all[0].ID)
	if err != nil || len(d) != 1 {
		t.Fatal(d, err)
	}
	if err := m.RestoreFile(ctx, all[1].ID, d[0].Path); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.ReadConf("conf.d/a.conf", false); got != "gzip on;\n" {
		t.Fatal(got)
	}
}

func TestParseBuild(t *testing.T) {
	c := parseBuild("nginx version: nginx/1.24.0\nconfigure arguments: --with-http_ssl_module --with-http_stub_status_module --with-stream=dynamic --add-dynamic-module=/b/x/http-geoip2-module")
	if c.Version != "nginx/1.24.0" || len(c.Modules) != 3 {
		t.Fatalf("%+v", c)
	}
}
