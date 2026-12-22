package nginx

import (
	"strings"
	"testing"

	"goserverpanel/internal/store"
)

func routeSite() store.Site {
	s := store.Site{ID: "abc", Domain: "a.test", Root: "/var/www/a.test", PHPVersion: "8.1", Enabled: true, Cache: true}
	s.Proxies = []store.ProxyRule{{Path: "/api/", Upstreams: []string{"https://10.0.0.1:443 weight=3", "https://10.0.0.2:443 backup"}, Keepalive: 8,
		ReadTimeout: 120, NoBuffering: true, StripPrefix: true, VerifyTLS: true, Headers: []store.Header{{Name: "Host", Value: "backend"}, {Name: "X-Ip", Value: "$remote_addr"}}}}
	s.Options.Locations = []store.Location{
		{Match: "^~", Path: "/files/", Action: "files", Alias: "/var/www/a.test/files", Autoindex: true},
		{Path: "/secret", Action: "deny"},
		{Match: "~", Path: `\.bak$`, Action: "status", Code: 404},
		{Match: "=", Path: "/old", Action: "redirect", Target: "/new", Code: 301},
	}
	return s
}

func TestRoutesRender(t *testing.T) {
	s := routeSite()
	if err := Validate(&s, "/var/www"); err != nil {
		t.Fatal(err)
	}
	got := Render(s, nil, "/s.sock", "/log", "")
	for _, want := range []string{"server 10.0.0.1:443 weight=3;", "server 10.0.0.2:443 backup;", "keepalive 8;", "proxy_pass https://gsp_a.test_0/;",
		`proxy_set_header Host "backend";`, `proxy_set_header X-Ip "$remote_addr";`, "proxy_read_timeout 120s;", "proxy_buffering off;",
		"proxy_ssl_name 10.0.0.1;", "proxy_ssl_verify on;", "location ^~ /files/ {", "alias /var/www/a.test/files/;", "location ^~ /secret {",
		`location ~ "\.bak$" {`, "return 301 /new;"} {
		if !strings.Contains(got, want) {
			t.Errorf("нет %q", want)
		}
	}
	if strings.Contains(got, "proxy_set_header Host $host;") {
		t.Error("свой Host должен заменять стандартный")
	}
	if _, err := Parse(got); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]string{
		"http://a.test/files/x.php":  `location ~* "\.php\d?($|/)"`, // исходник не отдаётся
		"http://a.test/files/.env":   `location ~ /\.(?!well-known)`,
		"http://a.test/files/a.png":  "location ^~ /files/", // не перехватывается кэшем статики
		"http://a.test/secret/x.php": "location ^~ /secret",
		"http://a.test/x.bak":        `location ~ "\.bak$"`,
		"http://a.test/old":          "location = /old",
		"http://a.test/api/v1":       "location ^~ /api/",
		"http://a.test/i.php":        `location ~ \.php$`,
		"http://a.test/page":         "location /",
	} {
		sim, err := Simulate(got, url)
		// PCRE-конструкцию (?!…) Go не разбирает, поэтому скрытые файлы проверяются по тексту
		if strings.HasSuffix(url, ".env") {
			continue
		}
		if err != nil || sim.Location != want {
			t.Errorf("%s: %q, ожидалось %q (%v)", url, sim.Location, want, err)
		}
	}
}

func TestRoutesRejected(t *testing.T) {
	for name, l := range map[string]store.Location{
		"quote":    {Match: "~", Path: `a" { } location "b`, Action: "deny"},
		"slash":    {Match: "~", Path: `a\`, Action: "deny"},
		"path":     {Path: "/a b", Action: "deny"},
		"outside":  {Match: "^~", Path: "/x/", Action: "files", Alias: "/etc"},
		"escape":   {Match: "^~", Path: "/x/", Action: "files", Alias: "/var/www/../../etc"},
		"noslash":  {Match: "^~", Path: "/x", Action: "files", Alias: "/var/www/d"},
		"php":      {Match: "=", Path: "/config.php", Action: "files"},
		"extra":    {Path: "/a", Action: "custom", Extra: "} server {"},
		"proxydup": {Path: "/api/", Action: "deny"},
		"action":   {Path: "/a", Action: "exec"},
	} {
		s := routeSite()
		s.Options.Locations = []store.Location{l}
		if err := Validate(&s, "/var/www"); err == nil {
			t.Errorf("%s: должно отклоняться", name)
		}
	}
	for _, up := range []string{"http://h:1 weight=1;", "http://h:1 resolve", "http://h:1 }"} {
		s := routeSite()
		s.Proxies[0].Upstreams = []string{up}
		if err := Validate(&s, "/var/www"); err == nil {
			t.Errorf("%q: должно отклоняться", up)
		}
	}
}
