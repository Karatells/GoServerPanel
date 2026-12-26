package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestDBXAccess(t *testing.T) {
	e := newEnv(t)
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	get := []string{"/databases", "/objects?db=shop", "/table?db=shop&name=a", "/definition?db=shop&name=a&type=event", "/cell?db=shop&name=a&col=b&key=c"}
	for _, eng := range []string{"mysql", "postgres"} {
		for _, p := range get {
			if code, _, _ := e.call("GET", "/api/dbx/"+eng+p, nil, viewer, nil); code != 403 {
				t.Errorf("viewer %s: %d", p, code)
			}
			if code, _, _ := e.call("GET", "/api/dbx/"+eng+p, nil, admin, nil); code != 400 {
				t.Errorf("сервер не запущен, %s %s: %d", eng, p, code)
			}
		}
		for _, p := range []string{"/rows", "/count", "/labels"} {
			body := map[string]any{"db": "shop", "schema": "public", "name": "a", "limit": 50}
			if code, _, _ := e.call("POST", "/api/dbx/"+eng+p, body, viewer, nil); code != 403 {
				t.Errorf("viewer %s: %d", p, code)
			}
		}
	}
	// системная база и удаление базы требуют пароля
	if code, m, _ := e.call("GET", "/api/dbx/mysql/objects?db=mysql", nil, admin, nil); code != 403 || m["need_elevate"] != true {
		t.Errorf("системная база: %d %v", code, m)
	}
	if code, m, _ := e.call("DELETE", "/api/db/mysql/databases/shop", nil, admin, nil); code != 403 || m["need_elevate"] != true {
		t.Errorf("удаление базы: %d %v", code, m)
	}
	if code, _, _ := e.call("GET", "/api/dbx/oracle/databases", nil, admin, nil); code != 404 {
		t.Errorf("неизвестная СУБД: %d", code)
	}
}

func TestDBXWriteAccess(t *testing.T) {
	e := newEnv(t)
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	bodies := map[string]map[string]any{
		"/changes": {"db": "shop", "schema": "public", "name": "a", "changes": []any{}},
		"/mass":    {"db": "shop", "schema": "public", "name": "a", "action": "delete", "want": 1},
		"/rename":  {"db": "shop", "to": "b"},
	}
	for _, eng := range []string{"mysql", "postgres"} {
		for p, body := range bodies {
			if code, _, _ := e.call("POST", "/api/dbx/"+eng+p, body, viewer, nil); code != 403 {
				t.Errorf("viewer %s %s: %d", eng, p, code)
			}
			e.app.Cfg.DryRun = true
			if code, m, _ := e.call("POST", "/api/dbx/"+eng+p, body, admin, nil); code != 400 || !strings.Contains(fmt.Sprint(m["error"]), "dry-run") {
				t.Errorf("dry-run %s %s: %d %v", eng, p, code, m)
			}
			e.app.Cfg.DryRun = false
			body["db"] = map[string]string{"mysql": "mysql", "postgres": "postgres"}[eng]
			if eng == "mysql" && p != "/rename" {
				if code, m, _ := e.call("POST", "/api/dbx/"+eng+p, body, admin, nil); code != 403 || m["need_elevate"] != true {
					t.Errorf("системная база %s: %d %v", p, code, m)
				}
			}
			body["db"] = "shop"
		}
		if code, _, _ := e.call("GET", "/api/dbx/"+eng+"/lookup?db=shop&schema=public&name=a&col=b&q=1", nil, viewer, nil); code != 403 {
			t.Errorf("viewer lookup: %d", code)
		}
	}
}

func TestDBXSQLAccess(t *testing.T) {
	e := newEnv(t)
	e.app.Cfg.DryRun = false
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	call := func(method, p string, body any, who *http.Cookie) (int, map[string]any) {
		code, m, _ := e.call(method, "/api/dbx/mysql"+p, body, who, nil)
		return code, m
	}
	for _, x := range [][2]string{{"POST", "/sessions"}, {"POST", "/sessions/a/run"}, {"POST", "/sessions/a/cancel"}, {"DELETE", "/sessions/a"}, {"GET", "/queries"}, {"POST", "/queries"}, {"DELETE", "/queries/a"}, {"GET", "/names?db=shop"}} {
		if code, _ := call(x[0], x[1], map[string]any{}, viewer); code != 403 {
			t.Errorf("viewer %s %s: %d", x[0], x[1], code)
		}
	}
	if code, m := call("POST", "/sessions", map[string]any{"db": "shop"}, admin); code != 403 || m["need_elevate"] != true {
		t.Errorf("сеанс без пароля: %d %v", code, m)
	}
	own := map[string]any{"db": "shop", "name": "a", "limit": 50, "action": "delete", "filter": map[string]any{"sql": "1=1"}}
	for _, p := range []string{"/rows", "/count", "/mass"} {
		if code, m := call("POST", p, own, admin); code != 403 || m["need_elevate"] != true {
			t.Errorf("своё условие без пароля %s: %d %v", p, code, m)
		}
	}
	if code, m := call("POST", "/sessions/zzz/run", map[string]any{"text": "SELECT 1"}, admin); code != 410 || m["closed"] != true {
		t.Errorf("чужой или закрытый сеанс: %d %v", code, m)
	}
	e.app.Cfg.DryRun = true
	if code, m := call("POST", "/sessions", map[string]any{"db": "shop"}, admin); code != 400 || !strings.Contains(fmt.Sprint(m["error"]), "dry-run") {
		t.Errorf("dry-run: %d %v", code, m)
	}
	code, m := call("POST", "/queries", map[string]any{"name": " Мои ", "db": "shop", "sql": "SELECT :id"}, admin)
	if code != 200 || m["name"] != "Мои" || m["id"] == "" {
		t.Fatalf("закладка: %d %v", code, m)
	}
	if code, _ := call("POST", "/queries", map[string]any{"name": "", "sql": "SELECT 1"}, admin); code != 400 {
		t.Errorf("закладка без имени: %d", code)
	}
	if code, _ := call("DELETE", "/queries/"+fmt.Sprint(m["id"]), nil, admin); code != 200 {
		t.Errorf("удаление закладки: %d", code)
	}
}

func TestDBXDDLAccess(t *testing.T) {
	e := newEnv(t)
	e.app.Cfg.DryRun = false
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	for _, eng := range []string{"mysql", "postgres"} {
		p := "/api/dbx/" + eng + "/ddl"
		drop := map[string]any{"op": "drop", "type": "table", "db": "shop", "schema": "public", "name": "a"}
		if code, _, _ := e.call("POST", p, drop, viewer, nil); code != 403 {
			t.Errorf("viewer: %d", code)
		}
		// условие проверки выполняется уже при показе плана
		if code, m, _ := e.call("POST", p, map[string]any{"op": "check_add", "plan": true, "db": "shop", "schema": "public", "name": "a", "expr": "1=1"}, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Errorf("проверка без пароля: %d %v", code, m)
		}
		sys := map[string]string{"mysql": "mysql", "postgres": "postgres"}[eng]
		if code, m, _ := e.call("POST", p, map[string]any{"op": "drop", "type": "table", "db": sys, "schema": "public", "name": "a"}, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Errorf("системная база: %d %v", code, m)
		}
		if code, m, _ := e.call("POST", p, map[string]any{"op": "move", "type": "table", "db": "shop", "schema": "public", "name": "a", "to": map[string]any{"db": sys, "schema": "x"}}, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Errorf("перенос в системную базу: %d %v", code, m)
		}
		for _, q := range []string{"/choices?db=" + sys, "/args?type=function&name=a&db=" + sys} {
			if code, _, _ := e.call("GET", "/api/dbx/"+eng+q, nil, viewer, nil); code != 403 {
				t.Errorf("viewer %s: %d", q, code)
			}
		}
	}
	if code, _, _ := e.call("POST", "/api/dbx/jobs/x/cancel", nil, viewer, nil); code != 403 {
		t.Errorf("viewer cancel: %d", code)
	}
}
