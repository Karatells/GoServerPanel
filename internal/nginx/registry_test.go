package nginx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Registry {
		if seen[d.Key] {
			t.Errorf("повтор %s", d.Key)
		}
		seen[d.Key] = true
		for _, bad := range []string{"on; include /x", "1}", "{", "a # b", `"x"`, "1;"} {
			if d.re.MatchString(bad) {
				t.Errorf("%s принимает %q", d.Key, bad)
			}
		}
	}
	for _, p := range Presets {
		for k, v := range p.Values {
			found := false
			for _, d := range Registry {
				if d.Key == k {
					found = true
					if !d.re.MatchString(v) {
						t.Errorf("пресет %s: %s=%q не проходит проверку", p.Title, k, v)
					}
				}
			}
			if !found {
				t.Errorf("пресет %s: неизвестная настройка %s", p.Title, k)
			}
		}
		if _, err := ApplySettings("events {\n}\nhttp {\n}\n", p.Values); err != nil {
			t.Errorf("пресет %s: %v", p.Title, err)
		}
	}
}

func TestApplyMultiArgSettings(t *testing.T) {
	conf := "events {\n}\nhttp {\n    ssl_protocols TLSv1 TLSv1.2; # ref\n    gzip   on;\n}\n"
	got := ReadSettings(conf)
	if got["ssl_protocols"] != "TLSv1 TLSv1.2" {
		t.Fatalf("%q", got["ssl_protocols"])
	}
	same, err := ApplySettings(conf, got)
	if err != nil || same != conf {
		t.Fatalf("неизменённые значения не должны переписывать файл: %v\n%s", err, same)
	}
	out, err := ApplySettings(conf, map[string]string{"ssl_protocols": "TLSv1.2 TLSv1.3", "large_client_header_buffers": "4 16k"})
	if err != nil || !strings.Contains(out, "ssl_protocols TLSv1.2 TLSv1.3; # ref") || !strings.Contains(out, "large_client_header_buffers 4 16k;") || !strings.Contains(out, "gzip   on;") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := ApplySettings(conf, map[string]string{"gzip_types": "text/css; include /etc/shadow"}); err == nil {
		t.Fatal("инъекция должна отклоняться")
	}
}

func TestExternal(t *testing.T) {
	m, dir := fakeManager(t)
	p := filepath.Join(dir, "conf", "conf.d", "z.conf")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte("gzip on;\nserver { server_tokens off; }\n"), 0o644)
	got := m.External()
	if got["gzip"] != "conf.d/z.conf" || got["server_tokens"] != "" {
		t.Fatal(got)
	}
}
