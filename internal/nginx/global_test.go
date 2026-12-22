package nginx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goserverpanel/internal/store"
)

func sampleGlobal() store.NginxGlobal {
	return store.NginxGlobal{
		Upstreams:  []store.Upstream{{Name: "back", Servers: []string{"10.0.0.1:80 weight=2", "10.0.0.2:80 backup"}, Balance: "least_conn", Keepalive: 4}},
		Zones:      []store.LimitZone{{Name: "api", Kind: "req", Rate: "10r/s"}, {Name: "c", Kind: "conn"}},
		Caches:     []store.CacheZone{{Name: "pages", Kind: "fastcgi"}},
		Maps:       []store.VarMap{{Name: "bot", Source: "$http_user_agent", Default: "0", Entries: []store.MapEntry{{From: "~*bot", To: "1"}}}, {Name: "lan", Geo: true, Default: "0", Entries: []store.MapEntry{{From: "10.0.0.0/8", To: "1"}}}},
		LogFormats: []store.LogFormat{{Name: "j", JSON: true, Fields: []string{"$status", "request_time"}}},
		RealIP:     store.RealIP{From: []string{"10.0.0.1"}, Recursive: true},
		CatchAll:   store.CatchAll{Action: "444"},
		Streams:    []store.Stream{{Name: "db", Listen: 3307, Servers: []string{"127.0.0.1:3306"}, Allow: []string{"10.0.0.0/8"}, Timeout: "10m"}},
	}
}

func TestGlobal(t *testing.T) {
	g := sampleGlobal()
	if err := ValidateGlobal(&g); err != nil {
		t.Fatal(err)
	}
	m, dir := fakeManager(t)
	m.Run.DryRun = true
	m.CacheDir = filepath.Join(dir, "cache")
	main := filepath.Join(dir, "conf", "nginx.conf")
	before, _ := os.ReadFile(main)
	if err := m.ApplyGlobal(context.Background(), g, false); err != nil {
		t.Fatal(err)
	}
	http, _ := os.ReadFile(filepath.Join(dir, "conf", "conf.d", "gsp-global.conf"))
	for _, want := range []string{"upstream back {", "server 10.0.0.2:80 backup;", "limit_req_zone $binary_remote_addr zone=api:10m rate=10r/s;",
		"fastcgi_cache_path " + filepath.Join(dir, "cache", "pages"), "map $http_user_agent $bot {", "geo $lan {", `log_format j escape=json '{"status":"$status","request_time":"$request_time"}';`,
		"real_ip_header X-Forwarded-For;", "return 444;"} {
		if !strings.Contains(string(http), want) {
			t.Errorf("нет %q\n%s", want, http)
		}
	}
	stream, _ := os.ReadFile(filepath.Join(dir, "conf", "gsp-stream.conf"))
	if !strings.Contains(string(stream), "listen 3307;") || !strings.Contains(string(stream), "deny all;") {
		t.Errorf("stream:\n%s", stream)
	}
	with, _ := os.ReadFile(main)
	if !strings.Contains(string(with), "gsp-stream.conf;") {
		t.Fatal("include не добавлен")
	}
	if err := m.ApplyGlobal(context.Background(), store.NginxGlobal{}, false); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(main)
	if strings.TrimSpace(string(after)) != strings.TrimSpace(string(before)) {
		t.Fatalf("nginx.conf не восстановлен:\n%s", after)
	}
	if _, err := os.Stat(filepath.Join(dir, "conf", "conf.d", "gsp-global.conf")); err == nil {
		t.Fatal("пустые объекты — файла быть не должно")
	}
}

func TestGlobalRejected(t *testing.T) {
	for name, mutate := range map[string]func(*store.NginxGlobal){
		"name":   func(g *store.NginxGlobal) { g.Upstreams[0].Name = "a b" },
		"server": func(g *store.NginxGlobal) { g.Upstreams[0].Servers = []string{"x:1; include /y"} },
		"key":    func(g *store.NginxGlobal) { g.Zones[0].Key = "$a; x" },
		"quote":  func(g *store.NginxGlobal) { g.Maps[0].Entries[0].To = `1"; "` },
		"slash":  func(g *store.NginxGlobal) { g.Maps[0].Default = `a\` },
		"word":   func(g *store.NginxGlobal) { g.Maps[0].Entries[0].From = "include" },
		"log":    func(g *store.NginxGlobal) { g.LogFormats[0].Fields = []string{"a'b"} },
		"port":   func(g *store.NginxGlobal) { g.Streams[0].Listen = 22 },
		"dup":    func(g *store.NginxGlobal) { g.Zones = append(g.Zones, g.Zones[0]) },
	} {
		g := sampleGlobal()
		mutate(&g)
		if ValidateGlobal(&g) == nil {
			t.Errorf("%s: должно отклоняться", name)
		}
	}
}
