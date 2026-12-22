package web

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer cmd.Process.Kill()
	time.Sleep(800 * time.Millisecond) // дольше, чем живёт кэш снимка
	_, out, _ = e.call("GET", "/api/processes", nil, admin, nil)
	var start float64
	for _, p := range out["procs"].([]any) {
		if m := p.(map[string]any); int(m["pid"].(float64)) == cmd.Process.Pid {
			start = m["start"].(float64)
		}
	}
	send := func(pid int, start float64, sig string, cookie *http.Cookie) (int, bool) {
		code, out, _ := e.call("POST", "/api/processes/signal", map[string]any{"signal": sig, "targets": []any{map[string]any{"pid": pid, "start": start}}}, cookie, nil)
		if code != 200 {
			return code, false
		}
		return code, out["results"].([]any)[0].(map[string]any)["ok"].(bool)
	}
	if code, _ := send(cmd.Process.Pid, start, "KILL", viewer); code != 403 {
		t.Errorf("viewer: %d", code)
	}
	if _, ok := send(cmd.Process.Pid, start+1, "KILL", admin); ok {
		t.Errorf("другой момент запуска — сигнал не должен уйти")
	}
	for _, pid := range []int{1, os.Getpid(), 999999999} {
		if _, ok := send(pid, 0, "KILL", admin); ok {
			t.Errorf("pid %d: ожидался отказ", pid)
		}
	}
	if _, ok := send(cmd.Process.Pid, start, "BOOM", admin); ok {
		t.Errorf("неизвестный сигнал должен отклоняться")
	}
	select {
	case <-done:
		t.Fatal("процесс убит запросом, который должен был быть отклонён")
	case <-time.After(200 * time.Millisecond):
	}
	if _, ok := send(cmd.Process.Pid, start, "KILL", admin); !ok {
		t.Fatalf("KILL своей цели не прошёл")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("процесс не завершился")
	}
}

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
