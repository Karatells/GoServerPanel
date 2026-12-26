package web

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goserverpanel/internal/store"
)

func TestDBServers(t *testing.T) {
	e := newEnv(t)
	e.app.Cfg.DryRun = false
	admin, viewer := e.login("admin"), e.login("viewer")
	for _, x := range [][2]string{{"GET", "/api/dbservers"}, {"POST", "/api/dbservers"}, {"GET", "/api/dbservers/key"}, {"DELETE", "/api/dbservers/x"}, {"GET", "/api/dbx/mysql/schema?db=a"}, {"POST", "/api/dbx/mysql/search"}, {"GET", "/api/db/r1/databases"}, {"GET", "/api/dbbackups?c=r1"}} {
		if code, _, _ := e.call(x[0], x[1], map[string]any{}, viewer, nil); code != 403 {
			t.Errorf("viewer %v: %d", x, code)
		}
	}
	in := map[string]any{"name": "Дальний", "engine": "mysql", "host": "127.0.0.1", "port": 1, "user": "u", "pass": "тайна"}
	if code, m, _ := e.call("POST", "/api/dbservers", in, admin, nil); code != 403 || m["need_elevate"] != true {
		t.Fatal("без пароля", code, m)
	}
	// пароль зашифрован и наружу не выходит
	sec, err := e.app.sealSecret("тайна")
	if err != nil || strings.Contains(sec, "тайна") {
		t.Fatal(sec, err)
	}
	if s, err := e.app.openSecret(sec); err != nil || s != "тайна" {
		t.Fatal(s, err)
	}
	if st, err := os.Stat(filepath.Join(e.app.Cfg.DataDir, "db.key")); err != nil || st.Mode().Perm() != 0o600 || st.Size() != 32 {
		t.Error(st, err)
	}
	_ = e.app.Store.Update(func(d *store.Data) error {
		d.DB.Servers = []store.DBServer{{ID: "r1", Name: "Дальний", Engine: "mysql", Host: "127.0.0.1", Port: 1, User: "u", Secret: sec}, {ID: "r2", Name: "Битый", Engine: "postgres", Host: "h", User: "u", Secret: "AAAA"}}
		return nil
	})
	defer e.app.CloseConns()
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/dbservers", nil)
	req.AddCookie(admin)
	resp, err := e.cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if body := string(b); resp.StatusCode != 200 || strings.Contains(body, sec) || !strings.Contains(body, "Дальний") {
		t.Error(resp.StatusCode, body)
	}
	// запрос уходит на выбранный сервер, а не на местный
	for path, want := range map[string]string{"/api/dbx/r1/databases": "не отвечает", "/api/dbx/r2/databases": "расшифрован", "/api/dbx/r3/databases": "не найден"} {
		if code, m, _ := e.call("GET", path, nil, admin, nil); code < 400 || !strings.Contains(m["error"].(string), want) {
			t.Error(path, code, m)
		}
	}
	if code, m, _ := e.call("PUT", "/api/dbx/r1/schedule", map[string]any{"db": "a", "every": "day", "keep": 1}, admin, nil); code != 400 || !strings.Contains(m["error"].(string), "местных") {
		t.Error("расписание", code, m)
	}
	if code, m, _ := e.call("POST", "/api/elevate", map[string]string{"password": "Sup3rSecretPass"}, admin, nil); code != 200 {
		t.Fatal(m)
	}
	// смена адреса без пароля отправила бы сохранённый пароль чужому серверу
	in["id"], in["host"] = "r1", "10.9.8.7"
	delete(in, "pass")
	if code, m, _ := e.call("POST", "/api/dbservers", in, admin, nil); code != 400 || !strings.Contains(m["error"].(string), "введите пароль") {
		t.Error(code, m)
	}
	in["host"] = "127.0.0.1"
	if code, m, _ := e.call("POST", "/api/dbservers", in, admin, nil); code != 400 || !strings.Contains(m["error"].(string), "Подключиться не удалось") {
		t.Error(code, m)
	}
	if code, _, _ := e.call("DELETE", "/api/dbservers/r1", nil, admin, nil); code != 200 {
		t.Error(code)
	}
	if code, _, _ := e.call("GET", "/api/dbx/r1/databases", nil, admin, nil); code != 404 {
		t.Error("остался", code)
	}
}
