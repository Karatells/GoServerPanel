package nginx

import (
	"os"
	"path/filepath"
	"testing"

	"goserverpanel/internal/store"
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

func TestRedirectLoops(t *testing.T) {
	r := func(pairs ...string) []store.Redirect {
		var out []store.Redirect
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, store.Redirect{From: pairs[i], To: pairs[i+1], Code: 301})
		}
		return out
	}
	for name, list := range map[string][]store.Redirect{
		"self": r("/a", "/a"), "prefix": r("/old", "/old-new"), "cycle": r("/a/", "/b/", "/b/", "/a/x"), "root": r("/", "/x"), "dup": r("/a", "/x", "/a", "/y"),
	} {
		if checkRedirects(list) == nil {
			t.Errorf("%s: должно отклоняться", name)
		}
	}
	if err := checkRedirects(r("/a", "/b", "/b", "/c", "/d", "https://example.com/d", "/e/", "/f?x=/e/")); err != nil {
		t.Error(err)
	}
}
