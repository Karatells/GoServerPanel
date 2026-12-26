package dbx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseSlow(t *testing.T) {
	l := parseSlow(strings.NewReader(`обрывок; прошлой записи
/usr/sbin/mariadbd, Version: 10.11
# Time: 261226 10:00:00
# User@Host: shop[shop] @ localhost []
# Thread_id: 8  Schema: shop  QC_hit: No
# Query_time: 2.500000  Lock_time: 0.000000  Rows_sent: 1  Rows_examined: 100
SET timestamp=1767000000;
SELECT * FROM t
 WHERE a = 5 AND s = 'it''s # "x"' AND id IN (1, 2,3);
# User@Host: shop[shop] @ localhost []
# Thread_id: 8  Schema: shop  QC_hit: No
# Query_time: 1.500000  Lock_time: 0.000000  Rows_sent: 1  Rows_examined: 50
SET timestamp=1767000100;
SELECT * FROM t WHERE a = 77 AND s = 'y' AND id IN (4);
# Time: 2026-12-26T10:00:00.000000Z
# User@Host: root[root] @ localhost []  Id:    11
# Query_time: 9.0  Lock_time: 0.0 Rows_sent: 0  Rows_examined: 7
use ` + "`my-shop`" + `;
SET timestamp=1767000200;
INSERT INTO t2 VALUES (1,'a'),(2,'b');
`))
	if len(l) != 2 {
		t.Fatalf("%d %+v", len(l), l)
	}
	if l[0].DB != "my-shop" || l[0].Query != "INSERT INTO t2 VALUES (?)" || l[0].Rows != 7 {
		t.Errorf("%+v", l[0])
	}
	if l[1].Query != "SELECT * FROM t WHERE a = ? AND s = ? AND id IN (?)" || l[1].DB != "shop" || l[1].User != "shop" || !strings.Contains(l[1].Sample, "it''s # ") || l[1].Count != 2 || l[1].Rows != 150 || l[1].Last.Unix() != 1767000100 {
		t.Errorf("%+v", l[1])
	}
}

func TestServer(t *testing.T) {
	each(t, []string{"CREATE TABLE a (id INT PRIMARY KEY, s INT, KEY (s))", "INSERT INTO a VALUES (1,1)"}, []string{"CREATE TABLE a (id int PRIMARY KEY, s int)", "CREATE INDEX ai ON a (s)", "INSERT INTO a VALUES (1,1)"}, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		s, err := m.Status(ctx, eng)
		if err != nil || s.Version == "" || s.Uptime <= 0 || s.MaxConns <= 0 || s.Conns <= 0 || s.Queries <= 0 || s.Cache <= 0 || s.Hits+s.Reads <= 0 {
			t.Errorf("%+v %v", s, err)
		}
		// один держит строку, другой ждёт
		hold, free := make(chan bool), make(chan bool)
		wait := make(chan error, 1)
		tab := map[string]string{MySQL: "gsp_test_dbx.a", Postgres: "a"}[eng]
		go func() {
			_ = m.write(ctx, eng, "gsp_test_dbx", func(e execFn) error {
				_, err := e("UPDATE "+tab+" SET s = 2 WHERE id = 1", nil)
				close(hold)
				<-free
				return err
			})
		}()
		<-hold
		go func() {
			wait <- m.write(ctx, eng, "gsp_test_dbx", func(e execFn) error {
				_, err := e("UPDATE "+tab+" SET s = 3 WHERE id = 1", nil)
				return err
			})
		}()
		var w *Process
		for i := 0; i < 40 && w == nil; i++ {
			time.Sleep(50 * time.Millisecond)
			l, err := m.Processes(ctx, eng)
			if err != nil {
				t.Fatal(err)
			}
			if i := slices.IndexFunc(l, func(p Process) bool { return len(p.By) == 1 && strings.Contains(p.Query, "s = 3") }); i >= 0 {
				w = &l[i]
				if k := slices.IndexFunc(l, func(p Process) bool { return p.ID == w.By[0] }); k < 0 || l[k].Tx < 0 {
					t.Errorf("виновник: %+v", l)
				}
			}
		}
		if w == nil {
			t.Fatal("ожидание не видно")
		}
		if err := m.Kill(ctx, eng, w.ID, false); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-wait:
			if err == nil {
				t.Error("запрос не остановлен")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("запрос продолжается")
		}
		close(free)

		z, err := m.Sizes(ctx, eng)
		if err != nil || len(z.Big) == 0 {
			t.Error(z, err)
		}
		if _, err := m.Slow(ctx, eng); err != nil {
			t.Error(err)
		}

		// переменные
		get := func(n string) Variable {
			t.Helper()
			l, err := m.Variables(ctx, eng)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(l, func(v Variable) bool { return v.Name == n })
			if i < 0 {
				t.Fatal("нет переменной", n)
			}
			return l[i]
		}
		str := func(s string) *string { return &s }
		if eng == MySQL {
			m.MySQLConfDir = t.TempDir()
			file := filepath.Join(m.MySQLConfDir, panelConf)
			was := get("long_query_time").Value
			if re, err := m.SetVariable(ctx, eng, "long_query_time", str("7.5"), true); err != nil || re {
				t.Fatal(re, err)
			}
			if v := get("long_query_time"); !strings.HasPrefix(v.Value, "7.5") || !v.Panel {
				t.Errorf("%+v", v)
			}
			if re, err := m.SetVariable(ctx, eng, "ft_min_word_len", str("3"), true); err != nil || !re {
				t.Error("только чтение", re, err)
			}
			if _, err := m.SetVariable(ctx, eng, "init_connect", str("SET NAMES 'utf8mb4' # a"), true); err != nil {
				t.Error(err)
			}
			// журнал медленных запросов: каталог создаётся, запрос попадает в отчёт
			root, _ := os.MkdirTemp("", "gsp")
			defer os.RemoveAll(root)
			_ = os.Chmod(root, 0o755)
			oldDir := slowDir
			slowDir = filepath.Join(root, "mysql")
			prev := get("slow_query_log_file").Value
			for _, x := range [][2]string{{"slow_query_log_file", slowDir + "/slow.log"}, {"long_query_time", "0.05"}, {"slow_query_log", "ON"}} {
				if _, err := m.SetVariable(ctx, eng, x[0], &x[1], false); err != nil {
					t.Fatal(x, err)
				}
			}
			m.Drop() // порог действует на новые подключения
			if _, err := m.strs(ctx, eng, "", "SELECT SLEEP(0.1), 'секрет'"); err != nil {
				t.Error(err)
			}
			sl, err := m.Slow(ctx, eng)
			if err != nil || !sl.On || len(sl.Top) == 0 || !slices.ContainsFunc(sl.Top, func(q SlowQuery) bool { return q.Query == "SELECT SLEEP(?), ?" && q.Max >= .1 }) {
				t.Errorf("%+v %v", sl, err)
			}
			slowDir = oldDir
			_, _ = m.SetVariable(ctx, eng, "slow_query_log", str("OFF"), false)
			_, _ = m.SetVariable(ctx, eng, "slow_query_log_file", &prev, false)
			b, _ := os.ReadFile(file)
			for _, x := range []string{"[mysqld]\n", "long_query_time = 7.5\n", "ft_min_word_len = 3\n", `init_connect = "SET NAMES 'utf8mb4' # a"`} {
				if !strings.Contains(string(b), x) {
					t.Errorf("нет %q в\n%s", x, b)
				}
			}
			for _, n := range []string{"long_query_time", "init_connect"} {
				if _, err := m.SetVariable(ctx, eng, n, nil, true); err != nil {
					t.Error(err)
				}
			}
			if b, _ = os.ReadFile(file); strings.Contains(string(b), "long_query_time") {
				t.Error("не убрана из файла")
			}
			_, _ = m.SetVariable(ctx, eng, "long_query_time", &was, false)
			for _, bad := range [][2]string{{"long_query_time", "много"}, {"нет", "1"}, {"no_such_variable", "1"}, {"long_query_time", "1\n[mysqld]\nx=1"}} {
				if _, err := m.SetVariable(ctx, eng, bad[0], &bad[1], true); err == nil {
					t.Error("принято", bad)
				}
			}
			return
		}
		if re, err := m.SetVariable(ctx, eng, "log_min_duration_statement", str("1234"), true); err != nil || re {
			t.Fatal(re, err)
		}
		time.Sleep(300 * time.Millisecond)
		m.Drop() // новое подключение видит новые настройки
		if v := get("log_min_duration_statement"); v.Value != "1234" || !v.Panel || v.Unit != "ms" {
			t.Errorf("%+v", v)
		}
		if re, err := m.SetVariable(ctx, eng, "max_connections", str("101"), true); err != nil || !re {
			t.Error(re, err)
		}
		if _, err := m.SetVariable(ctx, eng, "search_path", str("public, pg_catalog"), true); err != nil {
			t.Error(err)
		}
		for _, n := range []string{"log_min_duration_statement", "max_connections", "search_path"} {
			if _, err := m.SetVariable(ctx, eng, n, nil, true); err != nil {
				t.Error(err)
			}
		}
		if f, err := m.ConfFile(ctx, eng); err != nil || !strings.HasSuffix(f, "postgresql.auto.conf") {
			t.Error(f, err)
		} else if b, _ := os.ReadFile(f); strings.Contains(string(b), "max_connections") {
			t.Error("осталось в auto.conf")
		}
		for _, bad := range [][2]string{{"max_connections", "много"}, {"server_version", "1"}, {"no_such", "1"}} {
			if _, err := m.SetVariable(ctx, eng, bad[0], &bad[1], true); err == nil {
				t.Error("принято", bad)
			}
		}
	})
}
