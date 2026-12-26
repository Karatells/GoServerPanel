package dbx

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type runner struct {
	t *testing.T
	s *Session
}

func (r runner) try(sc Script) ([]*Event, *Ask, error) {
	r.t.Helper()
	list, ask, err := r.s.Prepare(sc)
	if err != nil || ask != nil {
		return nil, ask, err
	}
	var out []*Event
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = r.s.Run(ctx, list, sc, func(e *Event) error { out = append(out, e); return nil })
	return out, nil, err
}

// do выполняет текст и возвращает события; ошибка запроса проваливает проверку.
func (r runner) do(q string) (rows [][]any, last *Event) {
	r.t.Helper()
	ev, ask, err := r.try(Script{Text: q, Confirm: true})
	if err != nil || ask != nil {
		r.t.Fatalf("%s: %v %v", q, err, ask)
	}
	for _, e := range ev {
		switch e.T {
		case "error":
			r.t.Fatalf("%s: %s", q, e.Error)
		case "rows":
			rows = append(rows, e.Rows...)
		case "end":
			last = e
		case "done":
			last.Tx = e.Tx
		}
	}
	return rows, last
}

func TestSession(t *testing.T) {
	ddl := []string{"CREATE TABLE a (id int PRIMARY KEY, name varchar(20), n int)", "INSERT INTO a VALUES (1,'x',NULL),(2,'',5),(3,'z',7)", "CREATE TABLE big (id int PRIMARY KEY, b text)"}
	each(t, append(ddl, "INSERT INTO big WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM s WHERE i<1000) SELECT a.i*1000+b.i, REPEAT('x',50) FROM s a JOIN s b WHERE a.i<=300",
		"CREATE PROCEDURE two() BEGIN SELECT 1 AS a; SELECT 2 AS b; INSERT INTO a VALUES (50,'proc',1); END"),
		append(ddl, "INSERT INTO big SELECT i, repeat('x',50) FROM generate_series(1,300000) i"),
		func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
			ctx := context.Background()
			s, err := m.OpenSession(ctx, eng, "gsp_test_dbx", "u1")
			if err != nil {
				t.Fatal(err)
			}
			defer m.CloseSession(s)
			r := runner{t, s}
			if _, err := m.SessionOf(eng, s.ID, "u2"); !errors.Is(err, ErrNoSession) {
				t.Error("чужой сеанс")
			}
			// значения и правка результата
			ev, _, err := r.try(Script{Text: "SELECT n, id, name FROM a ORDER BY id"})
			if err != nil || len(ev) != 5 {
				t.Fatal(err, len(ev))
			}
			c, rows, end := ev[1], ev[2], ev[3]
			if c.Table == nil || c.Table.Name != "a" || c.Table.DB != "gsp_test_dbx" || strings.Join(c.Key, ",") != "id" || len(rows.Keys) != 3 || end.N != 3 || end.More {
				t.Fatalf("%+v %+v %+v", c, rows, end)
			}
			if rows.Rows[0][0] != nil || rows.Rows[1][2] != "" || rows.Rows[2][0] != "7" {
				t.Errorf("%v", rows.Rows)
			}
			v := "5"
			if err := m.ApplyChanges(ctx, eng, *c.Table, []Change{{Op: "update", Key: rows.Keys[1], Set: map[string]Val{"name": {V: &v}}}}); err != nil {
				t.Error("правка по метке из результата:", err)
			}
			if got, _ := r.do("SELECT name FROM a WHERE id=2"); got[0][0] != "5" {
				t.Error(got)
			}
			for _, q := range []string{"SELECT name FROM a", "SELECT id+1 AS id, name FROM a", "SELECT n AS id FROM a", "SELECT count(*) FROM a", "SELECT x.id FROM a x JOIN a y ON x.id=y.id"} {
				ev, _, _ := r.try(Script{Text: q})
				if ev[1].T != "cols" || ev[1].Table != nil {
					t.Errorf("%s: правка не должна быть доступна: %+v", q, ev[1])
				}
			}
			ev, _, _ = r.try(Script{Text: "SELECT *, id*2 AS d FROM a"})
			if ev[1].Table == nil || ev[1].Columns[3].Generated == "" || ev[1].Columns[1].Generated != "" {
				t.Errorf("вычисляемый столбец: %+v", ev[1])
			}
			// предел строк: быстро, и транзакция цела
			if _, e := r.do("BEGIN; INSERT INTO a VALUES (10,'tx',1)"); e.Tx != "open" || *e.Affected != 1 {
				t.Errorf("%+v", e)
			}
			start := time.Now()
			got, e := r.do("SELECT * FROM big")
			if len(got) != ResultRows || !e.More || e.Tx != "open" || time.Since(start) > 2*time.Second {
				t.Errorf("предел: %d %+v %v", len(got), e, time.Since(start))
			}
			if got, e = r.do("SELECT * FROM big LIMIT 200000"); len(got) != ResultRows || !e.More || e.Tx != "open" {
				t.Errorf("предел с LIMIT: %d %+v", len(got), e)
			}
			if got, _ := r.do("SELECT count(*) FROM a"); got[0][0] != "4" {
				t.Error("транзакция не пережила предел", got)
			}
			if _, e := r.do("ROLLBACK"); e.Tx != "" {
				t.Error(e.Tx)
			}
			if got, _ := r.do("SELECT count(*) FROM a"); got[0][0] != "3" {
				t.Error("откат", got)
			}
			// своё подключение: временная таблица
			r.do("CREATE TEMPORARY TABLE tmp (a int); INSERT INTO tmp VALUES (1),(2)")
			if got, _ := r.do("SELECT count(*) FROM tmp"); got[0][0] != "2" {
				t.Error(got)
			}
			// остановка: запрос исчезает с сервера, сеанс и временная таблица живы
			sleep := map[string]string{MySQL: "SELECT SLEEP(30) /* ses-cancel */", Postgres: "SELECT pg_sleep(30) /* ses-cancel */"}[eng]
			c2, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
			defer cancel()
			list, _, _ := s.Prepare(Script{Text: sleep + "; SELECT 1"})
			var last []*Event
			start = time.Now()
			if err := s.Run(c2, list, Script{}, func(e *Event) error { last = append(last, e); return nil }); err != nil || time.Since(start) > 3*time.Second {
				t.Fatal(err, time.Since(start))
			}
			if n := len(last); last[n-1].T != "done" || last[n-2].T != "error" && last[n-2].T != "end" {
				t.Errorf("остановка: %+v", last[n-2])
			}
			left := map[string]string{MySQL: "SELECT COUNT(*) FROM information_schema.processlist WHERE info LIKE '%ses-cancel%' AND id<>CONNECTION_ID()", Postgres: "SELECT count(*) FROM pg_stat_activity WHERE state='active' AND query LIKE '%ses-cancel%' AND pid<>pg_backend_pid()"}[eng]
			if x, err := m.strs(ctx, eng, "", left); err != nil || x[0][0] != "0" {
				t.Error("запрос остался", x, err)
			}
			for range 5 {
				if got, _ := r.do("SELECT count(*) FROM tmp"); got[0][0] != "2" {
					t.Error("сеанс после остановки", got)
				}
			}
			// ошибка с номером строки; остальное не выполняется
			ev, _, err = r.try(Script{Text: "SELECT 1;\n\nSELECT\n  1 +\n  FROM a;\nSELECT 3", Line: 10})
			if err != nil {
				t.Fatal(err)
			}
			er := ev[len(ev)-2]
			if er.T != "error" || er.Line != 14 {
				t.Errorf("ошибка: %+v", er)
			}
			// только чтение
			ev, _, err = r.try(Script{Text: "INSERT INTO a VALUES (99,'',1)", ReadOnly: true})
			if err != nil || ev[1].T != "error" {
				t.Errorf("только чтение: %v %+v", err, ev)
			}
			if _, _, err := r.try(Script{Text: "INSERT INTO a VALUES (99,'',1)"}); err != nil {
				t.Error("обратно к записи:", err)
			}
			if got, _ := r.do("DELETE FROM a WHERE id=99; SELECT count(*) FROM a"); got[0][0] != "3" {
				t.Error(got)
			}
			// вопросы до выполнения
			if _, ask, _ := r.try(Script{Text: "DELETE FROM a; SELECT :x"}); ask == nil || len(ask.Params) != 1 {
				t.Errorf("%+v", ask)
			}
			if _, ask, _ := r.try(Script{Text: "DELETE FROM a"}); ask == nil || len(ask.Danger) != 1 {
				t.Errorf("%+v", ask)
			}
			ev, _, err = r.try(Script{Text: "SELECT id FROM a WHERE id = :x", Params: map[string]string{"x": "2"}})
			if err != nil || ev[2].Rows[0][0] != "2" {
				t.Error(err, ev)
			}
			// планы
			for _, mode := range []string{"plan", "analyze"} {
				ev, _, err := r.try(Script{Text: "SELECT * FROM a x JOIN big y ON x.id=y.id ORDER BY y.b", Explain: mode})
				if err != nil || len(ev) < 4 || ev[2].T != "rows" {
					t.Fatalf("%s: %v %+v", mode, err, ev[len(ev)-2])
				}
				if s, ok := ev[2].Rows[0][0].(string); !ok || len(s) < 100 {
					t.Errorf("%s: %v", mode, ev[2].Rows)
				}
			}
			if _, _, err := r.try(Script{Text: "DELETE FROM a WHERE 1=0", Explain: "analyze"}); err == nil {
				t.Error("замер DELETE")
			}
			if eng == MySQL {
				got, _ := r.do("CALL two()")
				if len(got) != 2 {
					t.Error("наборы результатов процедуры", got)
				}
				if got, _ := r.do("UPDATE a SET n=1 WHERE id IN (1,2); SELECT ROW_COUNT()"); got[0][0] != "2" {
					t.Error("ROW_COUNT", got)
				}
				if _, e := r.do("SELECT 1/0"); len(e.Notes) == 0 {
					t.Error("нет предупреждения")
				}
			} else {
				if _, e := r.do("DO $$ BEGIN RAISE NOTICE 'привет; %', 1; END $$"); len(e.Notes) != 1 || !strings.Contains(e.Notes[0], "привет; 1") {
					t.Errorf("%+v", e.Notes)
				}
				ev, _, _ := r.try(Script{Text: "BEGIN; SELECT 1/0"})
				if d := ev[len(ev)-1]; d.Tx != "failed" {
					t.Errorf("%+v", d)
				}
				r.do("ROLLBACK")
				if _, _, err := r.try(Script{Text: "COPY a FROM STDIN"}); err == nil {
					t.Error("COPY FROM STDIN")
				}
			}
			// своё условие в таблице
			for q, want := range map[string]int64{"id > 1 AND id < 50 -- хвост": 2, "name = '?' OR id = 1": 1} {
				if n, err := m.Count(ctx, eng, ref("a"), Filter{SQL: q, Conds: []Cond{{Col: "id", Op: "ge", Val: "1"}}}); err != nil || n != want {
					t.Error(q, n, err)
				}
			}
			if _, err := m.Rows(ctx, eng, Query{Ref: ref("a"), Limit: 10, Filter: Filter{SQL: "1=1) OR (1=1"}}); err == nil {
				t.Error("скобки в условии")
			}
			// удаление базы закрывает сеанс; пределы
			var more []*Session
			for i := 0; ; i++ {
				x, err := m.OpenSession(ctx, eng, "gsp_test_dbx", "u1")
				if err != nil {
					if i != maxSessions-1 {
						t.Error(i, err)
					}
					break
				}
				more = append(more, x)
			}
			m.Release(eng, "gsp_test_dbx")
			if eng == Postgres {
				if _, err := m.SessionOf(eng, more[0].ID, "u1"); err == nil {
					t.Error("сеанс пережил удаление базы")
				}
			}
			m.expire(time.Now().Add(time.Hour))
			if n := len(m.pickSessions(func(*Session) bool { return true })); n != 0 {
				t.Error("забытые сеансы", n)
			}
		})
}
