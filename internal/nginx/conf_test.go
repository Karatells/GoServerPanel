package nginx

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	if _, err := Parse(out); err != nil {
		t.Errorf("результат не разбирается: %v", err)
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
	// -t -c файл проверяет копию; BADRELOAD проходит проверку, но «не принимается» при reload
	script := "#!/bin/sh\nd=" + dir + "/conf\n[ \"$2\" = -c ] && d=$(dirname \"$3\")\nif [ \"$1\" = -t ] && grep -rqw BAD $d; then echo \"bad directive in $d\" >&2; exit 1; fi\n"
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

func TestCandidateDoesNotTouchLiveFiles(t *testing.T) {
	m, dir := fakeManager(t)
	ctx := context.Background()
	live := filepath.Join(dir, "conf", "conf.d", "x.conf")
	// nginx в этом тесте фиксирует, что боевого файла во время проверки нет
	probe := "#!/bin/sh\nif [ \"$2\" = -c ]; then test -e " + live + " && exit 1; grep -q 'candidate' $(dirname \"$3\")/conf.d/x.conf || exit 1; fi\n"
	if err := os.WriteFile(m.Cfg.NginxBin, []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := m.WriteConf(ctx, "conf.d/x.conf", "# candidate\n", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live); err == nil {
		t.Fatal("проверка записала боевой файл")
	}
}

func TestStagingRewritesPathsAndLinks(t *testing.T) {
	m, dir := fakeManager(t)
	conf := filepath.Join(dir, "conf")
	m.Cfg.NginxAvailable, m.Cfg.NginxEnabled = filepath.Join(conf, "sites-available"), filepath.Join(conf, "sites-enabled")
	_ = os.MkdirAll(m.Cfg.NginxAvailable, 0o755)
	_ = os.MkdirAll(m.Cfg.NginxEnabled, 0o755)
	_ = os.WriteFile(filepath.Join(m.Cfg.NginxAvailable, "a.conf"), []byte("include "+conf+"/snippets/s;\n"), 0o644)
	_ = os.Symlink(filepath.Join(m.Cfg.NginxAvailable, "a.conf"), filepath.Join(m.Cfg.NginxEnabled, "a.conf"))
	st, err := m.newStaging()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(st.dir)
	p, _ := st.mapped(filepath.Join(m.Cfg.NginxEnabled, "a.conf"))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), conf+"/") || !strings.Contains(string(b), st.dir) {
		t.Fatalf("пути не переписаны: %s", b)
	}
	if target, _ := os.Readlink(p); !strings.HasPrefix(target, st.dir) {
		t.Fatalf("ссылка ведёт в боевой каталог: %s", target)
	}
}

func TestReloadRejectedRollsBack(t *testing.T) {
	m, dir := fakeManager(t)
	ctx := context.Background()
	logDir := filepath.Join(dir, "logs")
	_ = os.MkdirAll(logDir, 0o755)
	m.Cfg.NginxLogDir = logDir
	m.ReloadWait = 500 * time.Millisecond
	// «главный процесс» — сам тест; новых рабочих после reload не появится
	m.PidFile = filepath.Join(dir, "nginx.pid")
	_ = os.WriteFile(m.PidFile, []byte(strconv.Itoa(os.Getpid())), 0o644)
	p := filepath.Join(dir, "conf", "nginx.conf")
	_, err := m.WriteConf(ctx, "nginx.conf", sample+"# new\n", false)
	if err == nil {
		t.Fatal("ожидалась ошибка: nginx не принял конфигурацию")
	}
	if b, _ := os.ReadFile(p); string(b) != sample {
		t.Fatalf("файл не откатился: %v", err)
	}
}

func TestParseRoundTrip(t *testing.T) {
	cases := []string{
		sample,
		"",
		"# только комментарий",
		"events { worker_connections 768; }\n",
		"if ($a = \"b}{;\") { return 200 'x;{'; }\n",
		"location ~ \"^/a{2}$\" {\n  set $x ${host}y; # хвост\n}\n\n",
		"a\n  b\n  # c\n  d ;",
	}
	for _, c := range cases {
		f, err := Parse(c)
		if err != nil {
			t.Errorf("%q: %v", c, err)
			continue
		}
		if got := f.String(); got != c {
			t.Errorf("потери при разборе:\n%q\n%q", c, got)
		}
	}
	for _, bad := range []string{"a {", "}", "a", "a \"b;", "{ }", "a ${x;"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q должно отклоняться", bad)
		}
	}
	one := "events { worker_connections 768; }\nhttp {}\n"
	out, err := ApplySettings(one, map[string]string{"worker_connections": "10", "gzip": "on"})
	if err != nil || ReadSettings(out)["worker_connections"] != "10" || ReadSettings(out)["gzip"] != "on" {
		t.Errorf("блок в одну строку: %v %q", err, out)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(sample)
	f.Add("a 'b\\'c' ${d} { e; }")
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err == nil && p.String() != s {
			t.Fatalf("round trip: %q → %q", s, p.String())
		}
	})
}

func TestServerHeadersRepeatedInCacheLocation(t *testing.T) {
	s := store.Site{Domain: "a.com", Root: "/var/www/a.com/public_html", Cache: true, Extra: "add_header X-Frame-Options SAMEORIGIN always;"}
	out := Render(s, nil, "", "/var/log/nginx", "")
	if strings.Count(out, "add_header X-Frame-Options SAMEORIGIN always;") != 2 {
		t.Fatalf("заголовок должен быть и в server, и в location кэша:\n%s", out)
	}
}
