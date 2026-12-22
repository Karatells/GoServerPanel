package nginx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryDiffRestore(t *testing.T) {
	m, dir := fakeManager(t)
	m.HistoryDir = filepath.Join(dir, "history")
	ctx := WithNote(context.Background(), "admin", "тест", false)
	p := filepath.Join(dir, "conf", "conf.d", "a.conf")
	write := func(content string) {
		t.Helper()
		if _, err := m.WriteConf(ctx, "conf.d/a.conf", content, false); err != nil && !strings.Contains(err.Error(), "перезагрузка") {
			t.Fatal(err)
		}
	}
	m.Cfg.NginxLogDir = dir
	m.PidFile = filepath.Join(dir, "nopid") // nginx «не запущен»: reload не проверяется
	m.Run.DryRun = true
	write("# one\n")
	write("# two\n")
	_ = os.WriteFile(p, []byte("# hand\n"), 0o644)
	m.Snapshot()
	revs := m.Revisions()
	if len(revs) != 4 || revs[0].What != "изменения в обход панели" || revs[1].Who != "admin" {
		t.Fatalf("история: %+v", revs)
	}
	d, err := m.RevisionDiff(revs[1].ID, false)
	if err != nil || len(d) != 1 || d[0].Path != p {
		t.Fatalf("diff: %v %+v", err, d)
	}
	if err := m.Restore(ctx, revs[2].ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "# one\n" {
		t.Fatalf("восстановление: %q", b)
	}
	// первая версия — без a.conf: восстановление удаляет файл
	if err := m.Restore(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("лишний файл не удалён")
	}
	if err := m.Restore(ctx, 1); err == nil {
		t.Fatal("повторное восстановление должно сообщать, что менять нечего")
	}
}

func TestPendingRevertsUnconfirmed(t *testing.T) {
	m, dir := fakeManager(t)
	m.HistoryDir = filepath.Join(dir, "history")
	m.Run.DryRun = true
	p := filepath.Join(dir, "conf", "nginx.conf")
	ctx := WithNote(context.Background(), "admin", "порт", true)
	changedConf := strings.Replace(sample, "listen 80;", "listen 8081;", 1)
	if _, err := m.WriteConf(ctx, "nginx.conf", changedConf, false); err != nil {
		t.Fatal(err)
	}
	pend := m.PendingChange()
	if pend == nil {
		t.Fatal("смена порта должна требовать подтверждения")
	}
	if _, err := m.WriteConf(ctx, "nginx.conf", sample, false); err == nil || !strings.Contains(err.Error(), "подтвердите") {
		t.Fatalf("пока ждём подтверждения, другие изменения запрещены: %v", err)
	}
	// «перезапуск панели» после истечения срока
	pend.Deadline = time.Now().Add(-time.Second)
	if err := m.startPending(*pend); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100 && m.PendingChange() != nil; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, _ := os.ReadFile(p); string(b) != sample {
		t.Fatalf("неподтверждённое изменение не откатилось:\n%s", b)
	}
}

func TestHarmlessChangeNeedsNoConfirm(t *testing.T) {
	m, dir := fakeManager(t)
	m.HistoryDir = filepath.Join(dir, "history")
	m.Run.DryRun = true
	ctx := WithNote(context.Background(), "admin", "x", true)
	if _, err := m.WriteConf(ctx, "nginx.conf", sample+"# comment\n", false); err != nil {
		t.Fatal(err)
	}
	if m.PendingChange() != nil {
		t.Fatal("комментарий не должен требовать подтверждения")
	}
}

func TestDiff(t *testing.T) {
	d := Diff("a\nb\nc\n", "a\nB\nc\n")
	var got []string
	for _, l := range d {
		got = append(got, l.Op+l.Text)
	}
	if strings.Join(got, ",") != " a,-b,+B, c" {
		t.Fatal(got)
	}
}

func TestRisky(t *testing.T) {
	existing := func(a, b string) bool {
		return risky([]saved{{path: "f", data: []byte(a)}}, []change{{path: "f", data: []byte(b)}})
	}
	for _, c := range [][2]string{
		{"server { listen 80; }", "server { listen 81; }"},
		{"# x\n", "server { listen 8098; return 204; }\n"},
		{"server {\n}", "server { location / { deny all; } }"},
		{"a b;", "ssl_protocols TLSv1.3;"},
		{"server { listen 80; }", ""},
	} {
		if !existing(c[0], c[1]) {
			t.Errorf("должно быть рискованно: %q → %q", c[0], c[1])
		}
	}
	for _, c := range [][2]string{
		{"server { listen 80; }", "server {\n    listen 80; # тот же порт\n    gzip on;\n}"},
		{"gzip on;", "gzip off;"},
	} {
		if existing(c[0], c[1]) {
			t.Errorf("не должно быть рискованно: %q → %q", c[0], c[1])
		}
	}
}
