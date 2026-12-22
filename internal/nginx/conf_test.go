package nginx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goserverpanel/internal/config"
	"goserverpanel/internal/execx"
	"goserverpanel/internal/store"
)

const sample = `user www-data;
worker_processes auto;
pid /run/nginx.pid;
include /etc/nginx/modules-enabled/*.conf;

events {
	worker_connections 768;
	# multi_accept on;
}

http {
	sendfile on;
	keepalive_timeout 65;
	# server_tokens off;
	gzip on;

	server {
		listen 80;
		gzip off;
		client_max_body_size 1m;
	}
}
`

func TestReadSettings(t *testing.T) {
	v := ReadSettings(sample)
	if v["worker_processes"] != "auto" || v["worker_connections"] != "768" || v["keepalive_timeout"] != "65" || v["gzip"] != "on" {
		t.Fatalf("%v", v)
	}
	if v["server_tokens"] != "" || v["client_max_body_size"] != "" {
		t.Fatalf("директивы из комментария и вложенного server не должны считаться: %v", v)
	}
}

func TestApplySettings(t *testing.T) {
	out, err := ApplySettings(sample, map[string]string{
		"worker_processes": "4", "worker_connections": "2048", "server_tokens": "off",
		"keepalive_timeout": "", "client_max_body_size": "128m", "worker_rlimit_nofile": "65535",
	})
	if err != nil {
		t.Fatal(err)
	}
	v := ReadSettings(out)
	want := map[string]string{"worker_processes": "4", "worker_connections": "2048", "server_tokens": "off", "keepalive_timeout": "", "client_max_body_size": "128m", "worker_rlimit_nofile": "65535", "gzip": "on"}
	for k, w := range want {
		if v[k] != w {
			t.Errorf("%s = %q, ожидалось %q\n%s", k, v[k], w, out)
		}
	}
	if !strings.Contains(out, "\t\tgzip off;") || !strings.Contains(out, "\tserver_tokens off;") {
		t.Errorf("вложенный server не должен меняться, отступ должен сохраняться:\n%s", out)
	}
	if d, ok := braceDepth(out); !ok || d != 0 {
		t.Errorf("скобки нарушены")
	}
	if strings.Index(out, "worker_rlimit_nofile") > strings.Index(out, "events {") {
		t.Errorf("директива главного контекста должна стоять до events")
	}
	if _, err := ApplySettings(sample, map[string]string{"gzip": "on; evil"}); err == nil {
		t.Errorf("значение с мусором должно отклоняться")
	}
	same, _ := ApplySettings(out, map[string]string{"worker_processes": "4"})
	if same != out {
		t.Errorf("повторное применение не должно ничего менять")
	}
}

// fake nginx: -t проваливается, если в конфигурации есть слово BAD
func fakeManager(t *testing.T) (*Manager, string) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "nginx")
	script := "#!/bin/sh\nif grep -rq BAD " + dir + "/conf; then echo 'bad directive' >&2; exit 1; fi\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "conf", "conf.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "conf", "nginx.conf"), []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{NginxConfDir: filepath.Join(dir, "conf"), NginxBin: bin}
	return &Manager{Cfg: cfg, Run: &execx.Runner{DryRun: false}}, dir
}

func TestWriteConfRollback(t *testing.T) {
	m, dir := fakeManager(t)
	ctx := context.Background()
	p := filepath.Join(dir, "conf", "nginx.conf")
	// удачное сохранение создаёт резервную копию
	if _, err := m.WriteConf(ctx, "nginx.conf", sample+"# ok\n", false); err != nil {
		// reload (systemctl) в тестовой среде недоступен — это допустимо, важна запись
		if !strings.Contains(err.Error(), "перезагрузка") {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(p + ".gsp-bak"); string(b) != sample {
		t.Fatalf("нет резервной копии прежней версии")
	}
	// неудачное — откат
	before, _ := os.ReadFile(p)
	if _, err := m.WriteConf(ctx, "nginx.conf", sample+"BAD;\n", false); err == nil || !strings.Contains(err.Error(), "nginx -t") {
		t.Fatalf("ожидалась ошибка nginx -t, получено %v", err)
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Fatalf("файл не откатился")
	}
	// только проверка — файл не меняется
	if _, err := m.WriteConf(ctx, "nginx.conf", sample+"# check\n", true); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(p); string(again) != string(before) {
		t.Fatalf("проверка изменила файл")
	}
	// новый файл с ошибкой не остаётся
	if _, err := m.WriteConf(ctx, "conf.d/x.conf", "BAD;\n", false); err == nil {
		t.Fatalf("ожидалась ошибка")
	}
	if _, err := os.Stat(filepath.Join(dir, "conf", "conf.d", "x.conf")); err == nil {
		t.Fatalf("неудачный новый файл остался на диске")
	}
}

func TestConfNames(t *testing.T) {
	m, _ := fakeManager(t)
	for _, bad := range []string{"../etc/passwd", "conf.d/../../x.conf", "conf.d/a", "snippets/../x", "sites-enabled/x", "/etc/passwd", "conf.d/.hidden.conf", "conf.d/a b.conf"} {
		if _, _, err := m.confPathOf(bad); err == nil {
			t.Errorf("%q должно отклоняться", bad)
		}
	}
	if err := m.DeleteConf(context.Background(), "nginx.conf"); err == nil {
		t.Errorf("nginx.conf удалять нельзя")
	}
}

func TestExtraRendersAndValidates(t *testing.T) {
	s := store.Site{Domain: "a.com", Root: "/var/www/a.com/public_html", Extra: "add_header X-Test 1;\nlocation /api {\n  return 200;\n}"}
	if err := Validate(&s, "/var/www"); err != nil {
		t.Fatal(err)
	}
	out := Render(s, nil, "", "/var/log/nginx", "")
	if !strings.Contains(out, "    add_header X-Test 1;") || !strings.Contains(out, "    location /api {") {
		t.Fatalf("свои директивы не попали в конфиг:\n%s", out)
	}
	for _, bad := range []string{"}\nserver {", "location / {", "x;}\n}"} {
		s := store.Site{Domain: "a.com", Root: "/var/www/a.com/public_html", Extra: bad}
		if err := Validate(&s, "/var/www"); err == nil {
			t.Errorf("%q должно отклоняться (выход за server-блок)", bad)
		}
	}
}
