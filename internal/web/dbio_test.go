package web

import (
	"testing"
	"time"

	"goserverpanel/internal/store"
)

func TestScheduleDue(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	day := store.DBBackup{Every: "day", Hour: 3, Since: at("2026-12-20 12:00")}
	week := store.DBBackup{Every: "week", Day: 1, Hour: 3, Since: at("2026-12-20 12:00")} // 21.12 — понедельник
	for _, c := range []struct {
		s    store.DBBackup
		last string
		now  string
		want bool
	}{
		{day, "", "2026-12-20 23:59", false}, // только что включили
		{day, "", "2026-12-21 02:59", false},
		{day, "", "2026-12-21 03:00", true},
		{day, "2026-12-21 03:01", "2026-12-21 23:00", false},
		{day, "2026-12-21 03:01", "2026-12-24 10:00", true}, // сервер был выключен
		{week, "", "2026-12-21 02:00", false},
		{week, "", "2026-12-21 03:00", true},
		{week, "", "2026-12-23 12:00", true},
		{week, "2026-12-21 03:01", "2026-12-28 02:00", false},
		{week, "2026-12-21 03:01", "2026-12-28 03:00", true},
	} {
		if c.last != "" {
			c.s.Last = at(c.last)
		}
		if got := c.s.Due(at(c.now)); got != c.want {
			t.Errorf("%s %s: %v", c.s.Every, c.now, got)
		}
	}
}

func TestDBIOAccess(t *testing.T) {
	e := newEnv(t)
	e.app.Cfg.DryRun = false
	e.app.DBX.MySQLSocket, e.app.DBX.MySQLConf, e.app.DBX.PGSocketDir = "/nonexistent", "", "/nonexistent"
	admin, viewer := e.login("admin"), e.login("viewer")
	for _, x := range [][2]string{{"POST", "/api/dbx/mysql/export"}, {"GET", "/api/dbexport/a"}, {"GET", "/api/dbexport/a/state"}, {"POST", "/api/dbupload"}, {"PUT", "/api/dbupload/a"}, {"POST", "/api/dbx/mysql/preview"}, {"POST", "/api/dbx/mysql/import"}, {"POST", "/api/dbx/mysql/restore"}, {"POST", "/api/dbx/mysql/copy"}, {"GET", "/api/dbx/mysql/schedule"}, {"PUT", "/api/dbx/mysql/schedule"}, {"DELETE", "/api/dbbackups/mysql_a_20260101-000000.sql.gz"}} {
		if code, _, _ := e.call(x[0], x[1], map[string]any{}, viewer, nil); code != 403 {
			t.Errorf("viewer %v: %d", x, code)
		}
	}
	src := map[string]any{"from": "backup", "name": "mysql_a_20260101-000000.sql.gz"}
	for p, body := range map[string]map[string]any{
		"/export":   {"db": "mysql", "format": "csv", "name": "user"},
		"/export?q": {"db": "shop", "format": "csv", "sql": "SELECT 1"},
		"/import":   {"db": "shop", "source": src, "sql": map[string]any{}},
		"/restore":  {"db": "shop", "file": src["name"]},
		"/copy":     {"db": "shop", "to": "x"},
	} {
		if code, m, _ := e.call("POST", "/api/dbx/mysql"+p, body, admin, nil); code != 403 || m["need_elevate"] != true {
			t.Errorf("%s без пароля: %d %v", p, code, m)
		}
	}
	for _, s := range []map[string]any{{"from": "upload", "name": "../store.json"}, {"from": "upload", "name": "нет"}, {"from": "server", "name": "/etc/shadow"}, {"from": "backup", "name": "../store.json"}, {}} {
		if code, _, _ := e.call("POST", "/api/dbx/mysql/preview", map[string]any{"source": s}, admin, nil); code != 400 {
			t.Errorf("%v: %d", s, code)
		}
	}
	for _, db := range []string{"mysql", "", "postgres"} {
		if code, _, _ := e.call("POST", "/api/dbx/mysql/import", map[string]any{"db": db, "source": src, "sql": map[string]any{}}, admin, nil); code != 400 {
			t.Errorf("загрузка в %q: %d", db, code)
		}
	}
	// ссылка одноразовая и чужому не выдаётся
	code, m, _ := e.call("POST", "/api/dbx/mysql/export", map[string]any{"db": "shop", "name": "a", "format": "csv"}, admin, nil)
	if code != 200 {
		t.Fatal(code, m)
	}
	u := "/api/dbexport/" + m["token"].(string)
	if code, _, _ := e.call("GET", u, nil, admin, nil); code != 400 {
		t.Error("нет сервера базы:", code)
	}
	if code, m, _ := e.call("GET", u+"/state", nil, admin, nil); code != 200 || m["state"] != "failed" {
		t.Error(code, m)
	}
	if code, _, _ := e.call("GET", u, nil, admin, nil); code != 404 {
		t.Error("ссылка сработала дважды:", code)
	}
}
