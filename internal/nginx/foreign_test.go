package nginx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestForeignSites(t *testing.T) {
	m, dir := fakeManager(t)
	av, en := filepath.Join(dir, "available"), filepath.Join(dir, "enabled")
	m.Cfg.NginxAvailable, m.Cfg.NginxEnabled = av, en
	_ = os.MkdirAll(av, 0o755)
	_ = os.MkdirAll(en, 0o755)
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(av, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("legacy", "server { listen 443 ssl; server_name old.test; location / { proxy_pass http://127.0.0.1:1; } }")
	write("off", "server { listen 80; root /srv/off; }")
	write("gsp-x.conf", "server { listen 80; }")
	write("map.conf", "map $a $b { default 1; }")
	_ = os.Symlink(filepath.Join(av, "legacy"), filepath.Join(en, "legacy"))
	got := m.ForeignSites()
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	l, off := got[0], got[1]
	if !l.Enabled || !l.TLS || l.Names[0] != "old.test" || l.Proxies[0] != "http://127.0.0.1:1" || off.Enabled || off.Roots[0] != "/srv/off" {
		t.Fatalf("%+v %+v", l, off)
	}
}
