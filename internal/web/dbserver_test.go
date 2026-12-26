package web

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDBXServerAccess(t *testing.T) {
	e := newEnv(t)
	e.app.Cfg.DryRun = false
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	for _, eng := range []string{"mysql", "postgres"} {
		p := "/api/dbx/" + eng
		for _, x := range [][2]string{{"GET", "/accounts"}, {"GET", "/account?name=a"}, {"POST", "/account"}, {"GET", "/usage?name=a"}, {"GET", "/status"}, {"GET", "/processes"}, {"POST", "/kill"}, {"GET", "/variables"}, {"PUT", "/variables"}, {"GET", "/slow"}, {"DELETE", "/slow"}, {"GET", "/sizes"}} {
			if code, _, _ := e.call(x[0], p+x[1], map[string]any{}, viewer, nil); code != 403 {
				t.Errorf("viewer %v: %d", x, code)
			}
		}
		if code, m, _ := e.call("POST", p+"/account", map[string]any{"op": "drop", "name": "a"}, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Error("без пароля", code, m)
		}
		if code, m, _ := e.call("PUT", p+"/variables", map[string]any{"set": []any{}}, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Error("без пароля", code, m)
		}
	}
}

// Сервер с новыми настройками не поднялся: файл возвращается.
func TestRestartRollback(t *testing.T) {
	e := newEnv(t)
	e.app.DB.Run.DryRun = false
	dir := t.TempDir()
	calls, file := filepath.Join(dir, "calls"), filepath.Join(dir, "x.cnf")
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\necho \"$@\" >>"+calls+"\ngrep -q bad "+file+" && exit 1\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf = "/nonexistent", ""
	old := aliveWait
	aliveWait = 100 * time.Millisecond
	defer func() { aliveWait = old }()
	_ = os.WriteFile(file, []byte("bad"), 0o600)
	var out bytes.Buffer
	err := e.app.restartDB("mysql", "mariadb", file, []byte("good"), true, false)(context.Background(), &out)
	b, _ := os.ReadFile(file)
	c, _ := os.ReadFile(calls)
	if err == nil || string(b) != "good" || strings.Count(string(c), "restart mariadb") != 2 {
		t.Error(err, string(b), string(c), out.String())
	}
}
