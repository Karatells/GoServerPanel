package web

import "testing"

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
	if code, _, _ := e.call("GET", "/api/dbx/oracle/databases", nil, admin, nil); code != 400 {
		t.Errorf("неизвестная СУБД: %d", code)
	}
}
