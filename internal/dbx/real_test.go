package dbx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == DialCommand {
		if err := DialHelper(os.Args[2:]); err != nil {
			fmt.Print(err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Настоящие серверы задаются переменными; без них проверки пропускаются:
// DBX_MYSQL — сокеты через запятую, DBX_PG — каталог сокета, DBX_PG_OSUSER — системный пользователь.
func pgManager(t *testing.T) *Manager {
	t.Helper()
	dir := os.Getenv("DBX_PG")
	if dir == "" {
		t.Skip("нет DBX_PG")
	}
	m := &Manager{PGSocketDir: dir, PGUser: "postgres", PGOSUser: os.Getenv("DBX_PG_OSUSER")}
	t.Cleanup(m.Close)
	return m
}

func TestPGPeerAndCancel(t *testing.T) {
	m := pgManager(t)
	ctx := context.Background()
	r, err := m.strs(ctx, Postgres, "", "SELECT current_user, version(), $1::int + 1", 41)
	if err != nil {
		t.Fatal(err)
	}
	if r[0][0] != "postgres" || r[0][2] != "42" {
		t.Fatal(r)
	}
	c2, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = m.strs(c2, Postgres, "", "SELECT pg_sleep(20) /* dbx-cancel */")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatal(err, time.Since(start))
	}
	time.Sleep(200 * time.Millisecond)
	r, err = m.strs(ctx, Postgres, "", "SELECT count(*) FROM pg_stat_activity WHERE state='active' AND query LIKE '%dbx-cancel%' AND pid<>pg_backend_pid()")
	if err != nil || r[0][0] != "0" {
		t.Fatal("запрос остался на сервере", r, err)
	}
	if _, err = m.strs(ctx, Postgres, "", "CREATE TABLE dbx_no(a int)"); err == nil {
		t.Fatal("запись при чтении прошла")
	}
}

// each запускает проверку на каждом настоящем сервере; ddl готовит базу gsp_test_dbx.
func each(t *testing.T, my, pg []string, fn func(t *testing.T, m *Manager, eng string, ref func(string) Ref)) {
	const db = "gsp_test_dbx"
	ctx := context.Background()
	for _, sock := range strings.Split(os.Getenv("DBX_MYSQL"), ",") {
		if sock == "" {
			continue
		}
		t.Run("mysql "+filepathBase(sock), func(t *testing.T) {
			m := &Manager{MySQLSocket: sock}
			defer m.Close()
			p, _, err := m.mysqlPool()
			if err != nil {
				t.Fatal(err)
			}
			c, err := p.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for _, q := range append([]string{"SET SESSION sql_mode=''", "DROP DATABASE IF EXISTS " + db, "CREATE DATABASE " + db + " CHARACTER SET utf8mb4", "USE " + db}, my...) {
				if _, err := c.ExecContext(ctx, q); err != nil {
					t.Fatal(q, err)
				}
			}
			fn(t, m, MySQL, func(n string) Ref { return Ref{DB: db, Name: n} })
		})
	}
	if os.Getenv("DBX_PG") == "" {
		return
	}
	t.Run("postgres", func(t *testing.T) {
		m := pgManager(t)
		run := func(d, q string) {
			p, err := m.pgPool(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Exec(ctx, q); err != nil {
				t.Fatal(q, err)
			}
		}
		run("postgres", "DROP DATABASE IF EXISTS "+db)
		run("postgres", "CREATE DATABASE "+db)
		for _, q := range pg {
			run(db, q)
		}
		fn(t, m, Postgres, func(n string) Ref { return Ref{DB: db, Schema: "public", Name: n} })
	})
}

func filepathBase(p string) string { return p[strings.LastIndexByte(p, '/')+1:] }

func TestValues(t *testing.T) {
	long := strings.Repeat("я", 5000)
	png := "89504e470d0a1a0a0000000d49484452"
	each(t, []string{
		"CREATE TABLE `стра``нная \"т` (`id` bigint unsigned PRIMARY KEY, `d` decimal(65,30), `t` varchar(50), `e` enum('a','b''c'), `s` set('x','y'), `dt` datetime, `bit` bit(10), `bin` varbinary(100), `j` json, `long` longtext, `f` float, `g` point)",
		"INSERT INTO `стра``нная \"т` VALUES (18446744073709551615, '12345678901234567890123456789012345.123456789012345678901234567890', '', 'b''c', 'x,y', '0000-00-00 00:00:00', b'1000000001', x'" + png + "', '{\"a\":1}', '" + long + "', 0.1, ST_GeomFromText('POINT(1 2)')), (1, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL), (2, 0, 'NULL 😀', 'a', '', '2026-12-26 10:00:00', 0, '', '[]', 'x', 1, NULL)",
	}, []string{
		"CREATE TYPE en AS ENUM ('a','b''c')", "CREATE DOMAIN dom AS bytea",
		"CREATE TABLE \"стра`нная \"\"т\" (id numeric(20) PRIMARY KEY, d numeric(65,30), t varchar(50), e en, s int[], dt timestamptz, bit bit(10), bin dom, j jsonb, long text, f real, g point)",
		"INSERT INTO \"стра`нная \"\"т\" VALUES (18446744073709551615, '12345678901234567890123456789012345.123456789012345678901234567890', '', 'b''c', '{1,2}', 'infinity', B'1000000001', '\\x" + png + "', '{\"a\":1}', '" + long + "', 0.1, '(1,2)'), (1, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL), (2, 0, 'NULL 😀', 'a', '{}', now(), B'0000000000', '', '[]', 'x', 1, NULL)",
	}, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		r := ref("стра`нная \"т")
		p, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Rows) != 3 || p.More {
			t.Fatal(len(p.Rows))
		}
		for i, v := range p.Rows[0][1:] {
			if v != nil {
				t.Errorf("столбец %d: %v вместо NULL", i+1, v)
			}
		}
		if p.Rows[1][2] != "NULL 😀" {
			t.Error(p.Rows[1][2])
		}
		x := p.Rows[2]
		if x[0] != "18446744073709551615" || x[1] != "12345678901234567890123456789012345.123456789012345678901234567890" || x[2] != "" || x[3] != "b'c" || x[10] != "0.1" {
			t.Errorf("%v", x[:4])
		}
		if c, ok := x[7].(Cell); !ok || c.Mime != "image/png" || c.Size != 16 {
			t.Errorf("%+v", x[7])
		}
		if c, ok := x[9].(Cell); !ok || c.Size != 10000 || len([]rune(*c.Text)) != cellMax {
			t.Errorf("длинный текст: %T", x[9])
		}
		if want := map[string]string{MySQL: "513", Postgres: "1000000001"}[eng]; x[6] != want {
			t.Error(x[6])
		}
		if want := map[string]string{MySQL: "0000-00-00 00:00:00", Postgres: "infinity"}[eng]; x[5] != want {
			t.Error(x[5])
		}
		if v, bin, err := m.Value(ctx, eng, r, "long", p.Keys[2]); err != nil || bin || string(v) != long {
			t.Error(len(v), bin, err)
		}
		if v, bin, err := m.Value(ctx, eng, r, "bin", p.Keys[2]); err != nil || !bin || fmt.Sprintf("%x", v) != png {
			t.Error(v, bin, err)
		}
		// каждое условие находит именно свои строки
		dt := map[string]string{MySQL: "0000-00-00 00:00:00", Postgres: "infinity"}[eng]
		js := map[string]string{MySQL: `{"a":1}`, Postgres: `{"a": 1}`}[eng]
		if eng == MySQL {
			if ok, _ := m.isMaria(ctx); !ok {
				js = `{"a": 1}`
			}
		}
		for _, c := range []struct {
			c Cond
			n int64
		}{
			{Cond{Col: "id", Op: "eq", Val: "18446744073709551615"}, 1}, {Cond{Col: "id", Op: "eq", Val: "18446744073709551614"}, 0},
			{Cond{Col: "d", Op: "eq", Val: x[1].(string)}, 1}, {Cond{Col: "t", Op: "eq", Val: ""}, 1}, {Cond{Col: "t", Op: "null"}, 1},
			{Cond{Col: "t", Op: "nnull"}, 2}, {Cond{Col: "t", Op: "ne", Val: ""}, 2}, {Cond{Col: "t", Op: "contains", Val: "null"}, 1},
			{Cond{Col: "t", Op: "ncontains", Val: "null"}, 2}, {Cond{Col: "t", Op: "empty"}, 1}, {Cond{Col: "t", Op: "nempty"}, 1},
			{Cond{Col: "t", Op: "ends", Val: "😀"}, 1}, {Cond{Col: "t", Op: "re", Val: "^nu"}, 1}, {Cond{Col: "e", Op: "eq", Val: "b'c"}, 1},
			{Cond{Col: "f", Op: "eq", Val: "0.1"}, 1}, {Cond{Col: "f", Op: "ne", Val: "0.1"}, 2}, {Cond{Col: "bin", Op: "eq", Val: png}, 1},
			{Cond{Col: "bit", Op: "eq", Val: x[6].(string)}, 1}, {Cond{Col: "dt", Op: "eq", Val: dt}, 1}, {Cond{Col: "j", Op: "eq", Val: js}, 1},
			{Cond{Col: "s", Op: "eq", Val: x[4].(string)}, 1}, {Cond{Col: "id", Op: "in", In: []string{"1", "2", "3"}}, 2},
			{Cond{Col: "j", Op: "contains", Val: "a"}, 1}, {Cond{Col: "id", Op: "between", Val: "1", To: "5"}, 2}, {Cond{Col: "g", Op: "nnull"}, 1},
		} {
			if n, err := m.Count(ctx, eng, r, Filter{Conds: []Cond{c.c}}); err != nil || n != c.n {
				t.Errorf("%+v: %d, нужно %d (%v)", c.c, n, c.n, err)
			}
		}
		// сортировка по любому столбцу не ломает запрос
		for _, c := range p.Columns {
			if eng == MySQL && c.Kind == kGeo {
				continue
			}
			for _, desc := range []bool{false, true} {
				if _, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 2, Sort: []Sort{{c.Name, desc}}}); err != nil {
					t.Error(c.Name, err)
				}
			}
		}
		tb, err := m.Table(ctx, eng, r)
		if err != nil || len(tb.Key) != 1 || tb.Key[0] != "id" || len(tb.Columns) != 12 {
			t.Fatalf("%+v %v", tb, err)
		}
		if v := tb.Columns[3].Values; len(v) != 2 || v[1] != "b'c" {
			t.Error(v)
		}
	})
}

// Переход от строки к строке даёт те же строки, что и отсчёт сначала, в обе стороны.
func TestPaging(t *testing.T) {
	my := []string{"CREATE TABLE p (a varchar(10) NOT NULL, b int NOT NULL, c int, PRIMARY KEY (a, b))"}
	pg := []string{"CREATE TABLE p (a varchar(10) NOT NULL, b int NOT NULL, c int, PRIMARY KEY (a, b))", "CREATE TABLE nokey (a text)", "INSERT INTO nokey VALUES ('x'), ('x')", "CREATE TABLE many AS SELECT g::text a FROM generate_series(1, 3000) g"}
	var vals []string
	for i := range 47 {
		vals = append(vals, fmt.Sprintf("('%c''', %d, %d)", 'a'+i%3, i, i%5))
	}
	ins := "INSERT INTO p VALUES " + strings.Join(vals, ",")
	each(t, append(my, ins), append(pg, ins), func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		r := ref("p")
		for _, s := range [][]Sort{nil, {{"b", true}}, {{"a", true}}, {{"a", false}, {"b", true}}, {{"a", true}, {"b", false}}} {
			all, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 100, Sort: s})
			if err != nil {
				t.Fatal(err)
			}
			var got [][]any
			q := Query{Ref: r, Limit: 10, Sort: s}
			var last *Page
			for {
				p, err := m.Rows(ctx, eng, q)
				if err != nil {
					t.Fatal(s, err)
				}
				got = append(got, p.Rows...)
				if last != nil {
					back, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 10, Sort: s, Before: p.First})
					if err != nil || fmt.Sprint(back.Rows) != fmt.Sprint(last.Rows) {
						t.Fatal("назад", s, err)
					}
				}
				last = p
				if !p.More {
					break
				}
				q.After = p.End
			}
			if fmt.Sprint(got) != fmt.Sprint(all.Rows) || len(got) != 47 {
				t.Fatal(s, len(got))
			}
			end, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 7, Sort: s, Last: true})
			if err != nil || fmt.Sprint(end.Rows) != fmt.Sprint(all.Rows[40:]) {
				t.Fatal("конец", s, err)
			}
		}
		if p, err := m.Rows(ctx, eng, Query{Ref: r, Limit: 10, Sort: []Sort{{"c", false}}}); err != nil || p.End != "" {
			t.Error("переход по столбцу с NULL", err)
		}
		if eng == Postgres {
			p, err := m.Rows(ctx, eng, Query{Ref: ref("nokey"), Limit: 10})
			if err != nil || len(p.Keys) != 2 {
				t.Fatal(err)
			}
			if v, _, err := m.Value(ctx, eng, ref("nokey"), "a", p.Keys[1]); err != nil || string(v) != "x" {
				t.Error(string(v), err)
			}
			if p, err = m.Rows(ctx, eng, Query{Ref: ref("many"), Limit: 10, Offset: 2000}); err != nil || p.Rows[0][0] != "2001" || len(p.Keys) != 10 {
				t.Error("большой отступ", err)
			}
		}
	})
}

func TestMeta(t *testing.T) {
	each(t, []string{
		"CREATE TABLE cust (id int AUTO_INCREMENT PRIMARY KEY, num varchar(5), name varchar(50) NOT NULL DEFAULT 'гость' COMMENT 'имя', UNIQUE KEY u (num), KEY pre (name(10)))",
		"CREATE TABLE ord (id int PRIMARY KEY, cust_id int, total decimal(10,2) NOT NULL DEFAULT 0, at timestamp DEFAULT CURRENT_TIMESTAMP, up int GENERATED ALWAYS AS (id * 2) VIRTUAL, CONSTRAINT fk FOREIGN KEY (cust_id) REFERENCES cust (id) ON DELETE CASCADE, CONSTRAINT pos CHECK (total >= 0))",
		"INSERT INTO cust VALUES (1, 'n1', 'Иванов'), (2, 'n2', 'Петров')",
		"CREATE VIEW v AS SELECT id FROM cust", "CREATE TRIGGER trg BEFORE INSERT ON ord FOR EACH ROW SET NEW.total = 1",
		"CREATE PROCEDURE pr() SELECT 1", "CREATE FUNCTION fn() RETURNS int DETERMINISTIC RETURN 1", "CREATE EVENT ev ON SCHEDULE EVERY 1 DAY DO SELECT 1",
	}, []string{
		"CREATE TABLE cust (id serial PRIMARY KEY, num varchar(5) UNIQUE, name varchar(50) NOT NULL DEFAULT 'гость')", "COMMENT ON COLUMN cust.name IS 'имя'", "CREATE INDEX pre ON cust (lower(name) DESC) WHERE id > 0",
		"CREATE TABLE ord (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, cust_id int CONSTRAINT fk REFERENCES cust (id) ON DELETE CASCADE, total numeric(10,2) NOT NULL DEFAULT 0 CONSTRAINT pos CHECK (total >= 0), at timestamptz DEFAULT now(), up int GENERATED ALWAYS AS (cust_id * 2) STORED)",
		"INSERT INTO cust VALUES (1, 'n1', 'Иванов'), (2, 'n2', 'Петров')",
		"CREATE VIEW v AS SELECT id FROM cust", "CREATE FUNCTION tf() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'", "CREATE TRIGGER trg BEFORE INSERT ON ord FOR EACH ROW EXECUTE FUNCTION tf()",
		"CREATE PROCEDURE pr() LANGUAGE sql AS 'SELECT 1'", "CREATE FUNCTION fn(a int) RETURNS int LANGUAGE sql AS 'SELECT 1'", "CREATE SCHEMA пусто",
	}, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		dbs, err := m.Databases(ctx, eng)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range dbs {
			found = found || d.Name == "gsp_test_dbx" && !d.System
		}
		if !found {
			t.Error(dbs)
		}
		objs, err := m.Objects(ctx, eng, "gsp_test_dbx")
		if err != nil {
			t.Fatal(err)
		}
		types := map[string]int{}
		for _, o := range objs {
			types[o.Type]++
			if o.Type == "procedure" || o.Type == "function" || o.Type == "event" || o.Type == "sequence" {
				if d, err := m.Definition(ctx, eng, o.Type, o.ID, ref(o.Name)); err != nil || !strings.Contains(d, "CREATE") {
					t.Error(o, d, err)
				}
			}
		}
		if types["table"] != 2 || types["view"] != 1 || types["procedure"] != 1 || types["function"] < 1 {
			t.Error(types)
		}
		if eng == Postgres && types["schema"] != 2 || eng == MySQL && types["event"] != 1 {
			t.Error(types)
		}
		o, err := m.Table(ctx, eng, ref("ord"))
		if err != nil {
			t.Fatal(err)
		}
		if len(o.FKs) != 1 || o.FKs[0].Ref.Name != "cust" || o.FKs[0].OnDelete != "CASCADE" || o.FKs[0].Cols[0] != "cust_id" || o.FKs[0].RefCols[0] != "id" {
			t.Errorf("%+v", o.FKs)
		}
		if len(o.Checks) != 1 || len(o.Triggers) != 1 || o.Columns[4].Generated == "" {
			t.Errorf("%+v %+v %+v", o.Checks, o.Triggers, o.Columns[4])
		}
		c, err := m.Table(ctx, eng, ref("cust"))
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Refs) != 1 || c.Refs[0].Ref.Name != "ord" || c.Refs[0].RefCols[0] != "cust_id" || len(c.Indexes) != 3 || !c.Columns[0].Auto || c.Columns[2].Comment != "имя" {
			t.Errorf("%+v %+v", c.Refs, c.Indexes)
		}
		if d := c.Columns[2].Default; d == nil || !strings.HasPrefix(*d, "'гость'") {
			t.Error(*d)
		}
		if c.Columns[1].Default != nil {
			t.Error(*c.Columns[1].Default)
		}
		l, err := m.Labels(ctx, eng, ref("cust"), "id", []string{"1", "2", "9"})
		if err != nil || l["1"] != "Иванов" || len(l) != 2 {
			t.Error(l, err)
		}
		if l, err := m.Lookup(ctx, eng, ref("cust"), "id", "иван"); err != nil || len(l) != 1 || l[0] != [2]string{"1", "Иванов"} {
			t.Error(l, err)
		}
		if v, err := m.Table(ctx, eng, ref("v")); err != nil || v.Type != "view" || !strings.Contains(strings.ToLower(v.Def), "select") {
			t.Error(v, err)
		}
		if _, err := m.Table(ctx, eng, ref("нет")); err == nil {
			t.Error("несуществующая таблица")
		}
	})
}

func TestMySQLCancel(t *testing.T) {
	for _, sock := range strings.Split(os.Getenv("DBX_MYSQL"), ",") {
		if sock == "" {
			t.Skip("нет DBX_MYSQL")
		}
		m := &Manager{MySQLSocket: sock}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		_, err := m.strs(ctx, MySQL, "", "SELECT SLEEP(20) /* dbx-cancel */")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Error(err, time.Since(start))
		}
		time.Sleep(300 * time.Millisecond)
		r, err := m.strs(context.Background(), MySQL, "", "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE INFO LIKE 'SELECT SLEEP%'")
		if err != nil || r[0][0] != "0" {
			t.Error("запрос остался на сервере", r, err)
		}
		m.Close()
	}
}

// TestSpeed: таблица gsp_test_big.events на 10 млн строк создаётся отдельно; DBX_BIG=1 включает замер.
func TestSpeed(t *testing.T) {
	if os.Getenv("DBX_BIG") == "" {
		t.Skip("нет DBX_BIG")
	}
	run := func(m *Manager, eng string, r Ref) {
		ctx := context.Background()
		mark := func(name string, limit time.Duration, fn func() error) {
			start := time.Now()
			err := fn()
			d := time.Since(start)
			t.Logf("%-8s %-28s %v", eng, name, d.Round(time.Millisecond/10))
			if err != nil {
				t.Error(name, err)
			}
			if limit > 0 && d > limit {
				t.Errorf("%s: дольше %v", name, limit)
			}
		}
		var p *Page
		rows := func(q Query) func() error {
			q.Ref, q.Limit = r, 50
			return func() (err error) { p, err = m.Rows(ctx, eng, q); return err }
		}
		const lim = 300 * time.Millisecond
		mark("дерево", lim, func() error { _, err := m.Objects(ctx, eng, r.DB); return err })
		mark("структура", lim, func() error { _, err := m.Table(ctx, eng, r); return err })
		mark("первая страница", lim, rows(Query{}))
		mark("вторая", lim, rows(Query{After: p.End}))
		mark("последняя", lim, rows(Query{Last: true}))
		mark("предпоследняя", lim, rows(Query{Before: p.First}))
		by := []Sort{{"created", true}}
		mark("сортировка по индексу", lim, rows(Query{Sort: by}))
		mark("следующая по индексу", lim, rows(Query{Sort: by, After: p.End}))
		mark("фильтр по индексу", lim, rows(Query{Filter: Filter{Conds: []Cond{{Col: "user_id", Op: "eq", Val: "777"}}}}))
		mark("строка 9 000 000 отсчётом", 0, rows(Query{Offset: 9000000}))
		mark("сортировка без индекса", 0, rows(Query{Sort: []Sort{{"amount", false}}}))
		mark("точный подсчёт", 0, func() error { _, err := m.Count(ctx, eng, r, Filter{}); return err })
	}
	if s, _, _ := strings.Cut(os.Getenv("DBX_MYSQL"), ","); s != "" {
		m := &Manager{MySQLSocket: s}
		run(m, MySQL, Ref{DB: "gsp_test_big", Name: "events"})
		m.Close()
	}
	if os.Getenv("DBX_PG") != "" {
		run(pgManager(t), Postgres, Ref{DB: "gsp_test_big", Schema: "public", Name: "events"})
	}
}
