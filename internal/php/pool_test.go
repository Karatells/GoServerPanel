package php

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goserverpanel/internal/config"
	"goserverpanel/internal/execx"
)

func TestPool(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{Cfg: &config.Config{PHPEtcDir: dir, PHPSocketDir: "/run/php", WebUser: "www-data"}, Run: &execx.Runner{DryRun: true}}
	for _, v := range []string{"8.1", "8.3"} {
		_ = os.MkdirAll(filepath.Join(dir, v, "fpm", "pool.d"), 0o755)
	}
	ctx := context.Background()
	p := Pool{ID: "abc", Domain: "a.test", Base: []string{"/var/www/a.test"}, MaxChildren: 3, MemoryLimit: "128M", MaxExecution: 60}
	restore, err := m.EnsurePool(ctx, "8.1", p)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "8.1", "fpm", "pool.d", "gsp-abc.conf")
	b, _ := os.ReadFile(file)
	for _, want := range []string{"[gsp-abc]", "listen = /run/php/php8.1-gsp-abc.sock", "pm.max_children = 3", "open_basedir] = /var/www/a.test:/var/lib/php/gsp/abc:/usr/share/php", "memory_limit] = 128M"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("нет %q\n%s", want, b)
		}
	}
	restore(ctx)
	if _, err := os.Stat(file); err == nil {
		t.Fatal("restore должен убрать новый пул")
	}
	_, _ = m.EnsurePool(ctx, "8.1", p)
	_, _ = m.EnsurePool(ctx, "8.3", p)
	if err := m.RemovePools(ctx, "abc", "8.3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("пул старой версии должен быть удалён")
	}
	if _, err := os.Stat(filepath.Join(dir, "8.3", "fpm", "pool.d", "gsp-abc.conf")); err != nil {
		t.Fatal("пул текущей версии должен остаться")
	}
}
