package web

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProcessesAPI(t *testing.T) {
	e := newEnv(t)
	admin, viewer := e.login("admin"), e.login("viewer")
	if code, _, _ := e.call("GET", "/api/processes", nil, viewer, nil); code != 403 {
		t.Errorf("viewer не должен видеть процессы: %d", code)
	}
	code, out, _ := e.call("GET", "/api/processes", nil, admin, nil)
	if code != 200 {
		t.Fatalf("processes: %d", code)
	}
	procs, _ := out["procs"].([]any)
	if len(procs) < 2 {
		t.Fatalf("ожидался список процессов, получено %d", len(procs))
	}
	found := false
	for _, p := range procs {
		if int(p.(map[string]any)["pid"].(float64)) == os.Getpid() {
			found = true
		}
	}
	if !found {
		t.Errorf("текущий процесс не найден в списке")
	}
	for _, pid := range []string{"1", "0", "abc", "999999999"} {
		if code, _, _ := e.call("POST", "/api/processes/"+pid+"/signal", map[string]string{"signal": "KILL"}, admin, nil); code != 400 {
			t.Errorf("pid %s: ожидался отказ, получено %d", pid, code)
		}
	}
	if code, _, _ := e.call("POST", "/api/processes/"+itoa(os.Getpid())+"/signal", map[string]string{"signal": "KILL"}, admin, nil); code != 400 {
		t.Errorf("сигнал самой панели должен отклоняться: %d", code)
	}
	if code, _, _ := e.call("POST", "/api/processes/2/signal", map[string]string{"signal": "BOOM"}, admin, nil); code != 400 {
		t.Errorf("неизвестный сигнал должен отклоняться")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestNginxFilesAPI(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(filepath.Dir(e.cfg.NginxAvailable), "conf")
	e.app.Cfg.NginxConfDir = dir
	if err := os.MkdirAll(filepath.Join(dir, "conf.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte("worker_processes auto;\nevents {\n    worker_connections 768;\n}\nhttp {\n    gzip on;\n}\n"), 0o644)
	admin, viewer := e.login("admin"), e.login("viewer")
	if code, _, _ := e.call("GET", "/api/nginx/files", nil, viewer, nil); code != 403 {
		t.Errorf("viewer: %d", code)
	}
	code, out, _ := e.call("GET", "/api/nginx/files", nil, admin, nil)
	if code != 200 || len(out["files"].([]any)) != 1 {
		t.Fatalf("files: %d %v", code, out)
	}
	for _, name := range []string{"../../etc/passwd", "conf.d/../../x.conf", "/etc/passwd", "sites-enabled/x"} {
		if code, _, _ := e.call("GET", "/api/nginx/file?name="+name, nil, admin, nil); code != 400 {
			t.Errorf("%s: ожидался отказ, получено %d", name, code)
		}
		if code, _, _ := e.call("PUT", "/api/nginx/file", map[string]any{"name": name, "content": "x"}, admin, nil); code != 400 {
			t.Errorf("запись %s должна отклоняться: %d", name, code)
		}
	}
	if code, _, _ := e.call("PUT", "/api/nginx/file", map[string]any{"name": "conf.d/my.conf", "content": "client_max_body_size 5m;\n"}, admin, nil); code != 200 {
		t.Fatalf("создание файла: %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "conf.d", "my.conf")); string(b) != "client_max_body_size 5m;\n" {
		t.Errorf("файл не записан: %q", b)
	}
	if code, _, _ := e.call("PUT", "/api/nginx/file", map[string]any{"name": "conf.d/x.conf", "content": "server {\n"}, admin, nil); code != 400 {
		t.Errorf("несбалансированные скобки должны отклоняться: %d", code)
	}
	code, out, _ = e.call("GET", "/api/nginx/settings", nil, admin, nil)
	if v := out["values"].(map[string]any); code != 200 || v["worker_connections"] != "768" || v["gzip"] != "on" {
		t.Fatalf("settings: %d %v", code, out)
	}
	if code, _, _ := e.call("PUT", "/api/nginx/settings", map[string]any{"values": map[string]string{"worker_connections": "4096", "server_tokens": "off"}}, admin, nil); code != 200 {
		t.Fatalf("save settings: %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "nginx.conf")); !strings.Contains(string(b), "worker_connections 4096;") || !strings.Contains(string(b), "server_tokens off;") {
		t.Errorf("настройки не записаны:\n%s", b)
	}
	if code, _, _ := e.call("PUT", "/api/nginx/settings", map[string]any{"values": map[string]string{"gzip": "on;}"}}, admin, nil); code != 400 {
		t.Errorf("мусорное значение должно отклоняться: %d", code)
	}
	if code, _, _ := e.call("DELETE", "/api/nginx/file?name=nginx.conf", nil, admin, nil); code != 400 {
		t.Errorf("nginx.conf удалять нельзя")
	}
}
