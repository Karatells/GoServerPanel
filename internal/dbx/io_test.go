package dbx

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
)

func readAll(t *testing.T, o ImportRows, s string) (names []string, rows []string) {
	t.Helper()
	rr, err := o.open(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	for {
		f, err := rr.next()
		if err == io.EOF {
			return rr.names(), rows
		}
		if err != nil {
			t.Fatal(err)
		}
		var l []string
		for _, x := range f {
			if x.null {
				l = append(l, "∅")
			} else if x.quoted {
				l = append(l, "«"+x.s+"»")
			} else {
				l = append(l, x.s)
			}
		}
		rows = append(rows, strings.Join(l, "|"))
	}
}

func TestReadRows(t *testing.T) {
	win, _ := charmap.Windows1251.NewEncoder().String("имя;цена\r\nЧай;1,5\r\n")
	for _, c := range []struct {
		o        ImportRows
		in, want string
	}{
		{ImportRows{}, "a,b\n1,\"x,\"\"y\"\"\nz\"\n,\"\"\nNULL,\\N\n", "a,b: 1|«x,\"y\"\nz» / |«» / ∅|∅"},
		{ImportRows{}, "\ufeffa;b;c\r\n1;2,5;3\r\n\r\n4;5;6", "a,b,c: 1|2,5|3 / 4|5|6"},
		{ImportRows{}, win, "имя,цена: Чай|1,5"},
		{ImportRows{NoHead: true}, "1\t2\n3\t4\n", "столбец 1,столбец 2: 1|2 / 3|4"},
		{ImportRows{}, "a,a,\n1,2,3\n", "a,a_2,столбец 3: 1|2|3"},
		{ImportRows{}, "a\n5 \"дюймов\"\n", "a: 5 \"дюймов\""},
		{ImportRows{}, `[{"a":1,"b":"x"},{"b":null,"c":{"k":[1, 2]}},{"a":12345678901234567890}]`, `a,b,c: «1»|«x»|∅ / ∅|∅|«{"k":[1, 2]}» / «12345678901234567890»|∅|∅`},
		{ImportRows{}, "{\"a\":true}\n{\"a\":\"\"}\n", "a: «true» / «»"},
		{ImportRows{}, "[\n]", "ошибка"},
	} {
		if c.want == "ошибка" {
			if _, err := c.o.open(strings.NewReader(c.in)); err == nil {
				t.Errorf("%q: нет ошибки", c.in)
			}
			continue
		}
		n, r := readAll(t, c.o, c.in)
		if got := strings.Join(n, ",") + ": " + strings.Join(r, " / "); got != c.want {
			t.Errorf("%q:\n%s\n%s", c.in, got, c.want)
		}
	}
	p, err := PreviewRows(MySQL, ImportRows{}, strings.NewReader("i,b,d,day,ts,s\n1,3000000000,1.5,2024-01-02,31.12.2024 10:20,007\n,2,3,,,x\n"))
	if err != nil {
		t.Fatal(err)
	}
	var l []string
	for _, c := range p.Columns {
		l = append(l, c.Type)
	}
	if got := strings.Join(l, " "); got != "int bigint decimal(20,6) date datetime varchar(255)" {
		t.Error("типы:", got)
	}
}

func FuzzCSV(f *testing.F) {
	f.Add("a,b\n1,\"2\"\n", byte(','))
	f.Fuzz(func(t *testing.T, s string, d byte) {
		o := ImportRows{Format: "csv", Delim: string(rune(d % 128)), NoHead: true}
		rr, err := o.open(strings.NewReader(s))
		if err != nil {
			return
		}
		for i := 0; i < 1000; i++ {
			if _, err := rr.next(); err != nil {
				return
			}
		}
	})
}

func TestStripDefiner(t *testing.T) {
	for in, want := range map[string]string{
		"/*!50003 CREATE*/ /*!50017 DEFINER=`ro``ot`@`%`*/ /*!50003 TRIGGER t": "/*!50003 CREATE*/ /*!50017 */ /*!50003 TRIGGER t",
		"CREATE DEFINER = 'a b'@'localhost' PROCEDURE p":                       "CREATE  PROCEDURE p",
		"CREATE DEFINER=root@localhost SQL SECURITY DEFINER VIEW v":            "CREATE  SQL SECURITY DEFINER VIEW v",
		"CREATE DEFINER=CURRENT_USER() VIEW v":                                 "CREATE  VIEW v",
	} {
		if got := stripDefiner(in); got != want {
			t.Errorf("%s\n%s", got, want)
		}
	}
}

func TestSource(t *testing.T) {
	dir := t.TempDir()
	open := func(name string, b []byte) (string, string, error) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenSource(f, name)
		if err != nil {
			return "", "", err
		}
		defer s.Close()
		x, err := io.ReadAll(s)
		return s.Name, string(x), err
	}
	var gz, z, two bytes.Buffer
	g := gzip.NewWriter(&gz)
	_, _ = g.Write([]byte("SELECT 1"))
	_ = g.Close()
	zw := zip.NewWriter(&z)
	for _, n := range []string{"readme.md", "dir/data.CSV"} {
		w, _ := zw.Create(n)
		_, _ = w.Write([]byte("a,b"))
	}
	_ = zw.Close()
	zw = zip.NewWriter(&two)
	for _, n := range []string{"a.sql", "b.sql"} {
		_, _ = zw.Create(n)
	}
	_ = zw.Close()
	if n, s, err := open("x.sql.gz", gz.Bytes()); n != "x.sql" || s != "SELECT 1" || err != nil {
		t.Error(n, s, err)
	}
	if _, _, err := open("bad.gz", gz.Bytes()[:gz.Len()-6]); err == nil {
		t.Error("обрезанный gzip прочитан без ошибки")
	}
	if n, s, err := open("x.zip", z.Bytes()); n != "data.CSV" || s != "a,b" || err != nil {
		t.Error(n, s, err)
	}
	if _, _, err := open("two.zip", two.Bytes()); err == nil {
		t.Error("архив с двумя файлами")
	}
	if _, _, err := open("bad.xz", []byte("\xfd7zXZ\x00мусор")); err == nil {
		t.Error("испорченный xz прочитан без ошибки")
	}
}

func TestXLSX(t *testing.T) {
	var b bytes.Buffer
	x := newXLSX(&b)
	x.engine, x.head = MySQL, true
	cols := []*Column{{Name: "n<1>", Kind: kInt}, {Name: "s", Kind: kText}}
	for _, n := range []string{"очень длинное имя таблицы, больше тридцати одного знака", "a/b", "A/B"} {
		if err := x.begin(n, cols); err != nil {
			t.Fatal(err)
		}
		_ = x.row([][]byte{[]byte("5"), []byte("a<&>\x01 я")})
		_ = x.row([][]byte{[]byte("1234567890123456789"), nil})
		if err := x.end(); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.close(); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		r, _ := f.Open()
		d := xml.NewDecoder(r)
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(f.Name, err)
			}
		}
	}
	seen := map[string]bool{}
	for _, n := range x.names {
		if len([]rune(n)) > 31 || seen[strings.ToLower(n)] {
			t.Error("имя листа", n)
		}
		seen[strings.ToLower(n)] = true
	}
	if p := os.Getenv("XLSX_OUT"); p != "" {
		_ = os.WriteFile(p, b.Bytes(), 0o600)
	}
}

// Перенос туда и обратно во всех форматах: содержимое должно совпасть.
func TestRoundTrip(t *testing.T) {
	my := []string{
		"CREATE TABLE a (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY, d DECIMAL(40,10), f DOUBLE, s VARCHAR(100), t TEXT, dt DATETIME(3), day DATE, b BLOB, bi BIT(9), e ENUM('x','y'), js JSON, g GEOMETRY, gen INT AS (CHAR_LENGTH(s)) STORED)",
		"INSERT INTO a (id, d, f, s, t, dt, day, b, bi, e, js, g) VALUES (18446744073709551614, 123456789012345678901234567890.0123456789, 1.5e300, '=1+1', 'строка\nвторая', '2024-01-02 03:04:05.678', '2024-02-29', x'00ff27', b'101010101', 'y', '{\"a\": [1, \"я\"]}', ST_GeomFromText('POINT(1 2)')), (2, -0.5, 0, 'it''s \"q\"; -- \\\\x', '', NULL, NULL, '', NULL, NULL, NULL, NULL), (3, NULL, NULL, 'NULL', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL), (4, 0, 0, ' край ', '😀,;\t|', NULL, NULL, NULL, NULL, NULL, NULL, NULL)",
		"CREATE TABLE b LIKE a",
	}
	pg := []string{
		"CREATE TABLE a (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, d numeric, f float8, s varchar(100), t text, dt timestamptz, day date, b bytea, ok boolean, js jsonb, arr text[], gen int GENERATED ALWAYS AS (1) STORED)",
		"INSERT INTO a (id, d, f, s, t, dt, day, b, ok, js, arr) OVERRIDING SYSTEM VALUE VALUES (9223372036854775807, 123456789012345678901234567890.0123456789, 1.5e300, '=1+1', E'строка\\nвторая', '2024-01-02 03:04:05.678+00', '2024-02-29', '\\x00ff27', true, '{\"a\": [1, \"я\"]}', '{a,\"b,c\",NULL}'), (2, -0.5, 'NaN', E'it''s \"q\"; -- \\\\x', '', NULL, NULL, '', false, NULL, NULL), (3, NULL, NULL, 'NULL', NULL, NULL, NULL, NULL, NULL, NULL, NULL), (4, 0, 0, ' край ', E'😀,;\\t|', NULL, NULL, NULL, NULL, NULL, NULL)",
		"CREATE TABLE b (LIKE a INCLUDING ALL)",
	}
	each(t, my, pg, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		sum := func(n string) string {
			q := "SELECT md5(string_agg(x::text, '|' ORDER BY id)) FROM " + n + " x"
			if eng == MySQL {
				q = "SELECT id, d, f, s, t, dt, day, HEX(b), bi+0, e, js, ST_AsText(g), gen FROM " + Quote(eng, "gsp_test_dbx") + "." + n + " ORDER BY id"
			}
			r, err := m.strs(ctx, eng, "gsp_test_dbx", q)
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(r)
		}
		want := sum("a")
		for _, e := range []Export{{Format: "csv", Raw: true}, {Format: "csv", Raw: true, Delim: ";", Charset: "utf8bom"}, {Format: "tsv", Raw: true}, {Format: "json"}, {Format: "jsonl"}} {
			e.Ref = ref("a")
			var b bytes.Buffer
			if err := m.Export(ctx, eng, e, &b); err != nil {
				t.Fatal(e.Format, err)
			}
			if e.Format == "json" && !json.Valid(b.Bytes()) {
				t.Error("испорченный JSON")
			}
			o := ImportRows{Ref: ref("b"), Clear: true}
			p, err := PreviewRows(eng, o, bytes.NewReader(b.Bytes()))
			if err != nil {
				t.Fatal(e.Format, err)
			}
			for _, n := range p.Names {
				if n == "gen" {
					n = ""
				}
				o.Map = append(o.Map, n)
			}
			if _, n, err := m.LoadRows(ctx, eng, o, bytes.NewReader(b.Bytes()), func(int64) {}); err != nil || n != 4 {
				t.Fatalf("%s: %v, строк %d\n%s", e.Format, err, n, b.String())
			}
			if got := sum("b"); got != want {
				t.Errorf("%s %q: содержимое изменилось\n%s\n%s\n%s", e.Format, e.Delim, got, want, b.String())
			}
		}
		// INSERT, загруженный как дамп
		r := ddlRun{t, m, eng}
		r.do(DDL{Op: "truncate", Ref: ref("b")})
		var b bytes.Buffer
		if err := m.Export(ctx, eng, Export{Ref: ref("a"), Format: "insert"}, &b); err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(b.String(), "INSERT INTO "+Quote(eng, "a"), "INSERT INTO "+Quote(eng, "b"), 1)
		if _, err := m.ImportSQL(ctx, eng, ImportSQL{DB: "gsp_test_dbx"}, strings.NewReader(text), io.Discard, func(int64) {}); err != nil {
			t.Fatal(err, text)
		}
		if got := sum("b"); got != want {
			t.Errorf("insert: содержимое изменилось\n%s\n%s", got, want)
		}

		// выборка: фильтр, выделенные строки, запрос, защита от формул
		pg1, err := m.Rows(ctx, eng, Query{Ref: ref("a"), Limit: 10, Sort: []Sort{{"id", false}}})
		if err != nil {
			t.Fatal(err)
		}
		get := func(e Export) string {
			t.Helper()
			var b bytes.Buffer
			if err := m.Export(ctx, eng, e, &b); err != nil {
				t.Fatal(err)
			}
			return b.String()
		}
		if s := get(Export{Ref: ref("a"), Format: "csv", Cols: []string{"id", "s"}, Keys: pg1.Keys[:2], NoHead: true}); strings.Count(s, "\r\n") != 2 || !strings.Contains(s, "3,\"NULL\"") {
			t.Error("выделенные строки", s)
		}
		if s := get(Export{Ref: ref("a"), Format: "csv", Cols: []string{"s"}, Filter: Filter{Conds: []Cond{{Col: "s", Op: "starts", Val: "="}}}}); s != "s\r\n'=1+1\r\n" {
			t.Errorf("формула: %q", s)
		}
		if s := get(Export{Ref: Ref{DB: "gsp_test_dbx"}, SQL: "SELECT id, s FROM a WHERE id = 3;", Format: "jsonl"}); s != "{\"id\":3,\"s\":\"NULL\"}\n" {
			t.Error("запрос", s)
		}
		if err := m.Export(ctx, eng, Export{Ref: Ref{DB: "gsp_test_dbx"}, SQL: "SELECT 1; SELECT 2", Format: "csv"}, io.Discard); err == nil {
			t.Error("два запроса")
		}
		if err := m.Export(ctx, eng, Export{Ref: Ref{DB: "gsp_test_dbx"}, SQL: "DELETE FROM a", Format: "csv"}, io.Discard); err == nil || sum("a") != want {
			t.Error("выгрузка изменила данные", err)
		}
		var z bytes.Buffer
		if err := m.Export(ctx, eng, Export{Ref: Ref{DB: "gsp_test_dbx"}, Tables: []Ref{ref("a"), ref("b")}, Format: "csv"}, &z); err != nil {
			t.Fatal(err)
		}
		if zr, err := zip.NewReader(bytes.NewReader(z.Bytes()), int64(z.Len())); err != nil || len(zr.File) != 2 {
			t.Error("архив", err)
		}

		// совпавшие ключи и ошибки
		load := func(o ImportRows, s string) (int64, error) {
			o.Ref = ref("b")
			p, err := PreviewRows(eng, o, strings.NewReader(s))
			if err != nil {
				return 0, err
			}
			o.Map = p.Names
			_, n, err := m.LoadRows(ctx, eng, o, strings.NewReader(s), func(int64) {})
			return n, err
		}
		if _, err := load(ImportRows{}, "id,s\n77,x\n3,новое\n"); err == nil || !strings.Contains(err.Error(), "строка 3") {
			t.Error("совпавший ключ:", err)
		}
		if sum("b") != want {
			t.Error("неудачная загрузка оставила строки")
		}
		if _, err := load(ImportRows{Conflict: "skip"}, "id,s\n3,новое\n5,пять\n"); err != nil {
			t.Error(err)
		}
		if _, err := load(ImportRows{Conflict: "update"}, "id,s\n3,новое\n6,шесть\n"); err != nil {
			t.Error(err)
		}
		q, _ := m.strs(ctx, eng, "gsp_test_dbx", "SELECT s FROM "+map[string]string{MySQL: "gsp_test_dbx.b", Postgres: "b"}[eng]+" WHERE id IN (3,5,6) ORDER BY id")
		if fmt.Sprint(q) != "[[новое] [пять] [шесть]]" {
			t.Error("совпавшие ключи", q)
		}
		if _, err := load(ImportRows{}, "id,d\n10,\"1,5\"\n11,abc\n"); err == nil || !strings.Contains(err.Error(), "строка 3") {
			t.Error("не число:", err)
		}
		// новая таблица
		o := ImportRows{Ref: ref("новая"), Map: []string{"n", "когда"}, Create: []*Column{{Name: "n", Type: "int", Null: true}, {Name: "когда", Type: "date", Null: true}}}
		if _, n, err := m.LoadRows(ctx, eng, o, strings.NewReader("n;когда\n1;31.12.2024\n2;\n"), func(int64) {}); err != nil || n != 2 {
			t.Error("новая таблица", n, err)
		}
		o.Name = "новая2"
		if _, _, err := m.LoadRows(ctx, eng, o, strings.NewReader("n;когда\n1;мусор\n"), func(int64) {}); err == nil {
			t.Error("мусор в дате")
		}
		if _, err := m.Table(ctx, eng, ref("новая2")); err == nil {
			t.Error("пустая таблица осталась")
		}
	})
}

func TestImportSQL(t *testing.T) {
	each(t, nil, nil, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		run := func(o ImportSQL, s string) (*ImportResult, string, error) {
			o.DB = "gsp_test_dbx"
			var out bytes.Buffer
			r, err := m.ImportSQL(ctx, eng, o, strings.NewReader(s), &out, func(int64) {})
			return r, out.String(), err
		}
		one := func(q string) string {
			r, err := m.strs(ctx, eng, "gsp_test_dbx", q)
			if err != nil {
				return ErrText(err)
			}
			return fmt.Sprint(r)
		}
		if eng == MySQL {
			dump := "\ufeff/*!40101 SET NAMES utf8mb4 */;\nSET @@GLOBAL.GTID_PURGED='x';\nCREATE DATABASE IF NOT EXISTS `other`;\nUSE `other`;\nDROP TABLE IF EXISTS `t`;\nCREATE TABLE t (id INT PRIMARY KEY, s LONGTEXT);\nLOCK TABLES `t` WRITE;\nINSERT INTO t VALUES (1,'a;b'),(2,'c\\'d');\nUNLOCK TABLES;\nDELIMITER ;;\n/*!50003 CREATE*/ /*!50017 DEFINER=`root`@`localhost`*/ /*!50003 TRIGGER tr BEFORE INSERT ON t FOR EACH ROW BEGIN SET NEW.s = CONCAT(NEW.s, '!'); END */;;\nDELIMITER ;\nCREATE DEFINER=`root`@`localhost` SQL SECURITY DEFINER VIEW v AS SELECT * FROM t;\nGRANT ALL ON *.* TO 'evil'@'%';\nINSERT INTO t VALUES (3,'x');\nUSE mysql;\nDELETE FROM user;\n"
			r, out, err := run(ImportSQL{}, dump)
			if err != nil {
				t.Fatal(err, out)
			}
			if got := one("SELECT s FROM gsp_test_dbx.v ORDER BY id"); got != "[[a;b] [c'd] [x!]]" {
				t.Error("данные", got)
			}
			if r.Keeper == "" || len(r.Skipped) != 4 {
				t.Error("итог", r)
			}
			if got := one("SELECT COUNT(*) FROM mysql.user WHERE User = 'root'"); got == "[[0]]" {
				t.Fatal("дамп добрался до mysql.user")
			}
			// процедура от имени временного пользователя не видит чужих баз, а сам он не может войти
			if _, out, err := run(ImportSQL{}, "CREATE PROCEDURE steal() SELECT * FROM mysql.user;"); err == nil {
				if got := one("CALL gsp_test_dbx.steal()"); !strings.Contains(got, "denied") {
					t.Error("процедура из дампа прочитала пользователей:", got, out)
				}
			}
			for _, bad := range []string{"INSERT INTO mysql.db SELECT * FROM mysql.db", "SELECT 1 INTO OUTFILE '/tmp/gsp-evil'", "CREATE TABLE gsp_test_big.zz (a INT)", "SET GLOBAL general_log = 1"} {
				if r, _, err := run(ImportSQL{}, bad+";"); err == nil && r.Done > 0 {
					t.Error("выполнилось:", bad)
				}
			}
			if r, _, err = run(ImportSQL{}, "INSERT INTO t VALUES (9,'z');\nUSE mysql;\nDELETE FROM user;"); err != nil || r.Done != 1 {
				t.Error("чужая база после своей", r, err)
			}
			r, _, err = run(ImportSQL{Continue: true}, "INSERT INTO t VALUES (10,'a');\nINSERT INTO nope VALUES (1);\nINSERT INTO t VALUES (11,'b');")
			if err != nil || r.Done != 2 || r.Failed != 1 {
				t.Error("продолжать после ошибки", r, err)
			}
			if _, _, err = run(ImportSQL{}, "SELECT 1;\n\n\nINSERT INTO nope VALUES (1);"); err == nil || !strings.HasPrefix(err.Error(), "строка 4:") {
				t.Error("номер строки", err)
			}
			for _, q := range []string{"DROP TRIGGER tr", "DROP VIEW v", "DROP PROCEDURE steal"} {
				_ = m.write(ctx, eng, "", func(e execFn) error {
					_, err := e(q[:strings.LastIndex(q, " ")+1]+"gsp_test_dbx."+q[strings.LastIndex(q, " ")+1:], nil)
					return err
				})
			}
			if r, _, err := run(ImportSQL{}, "SELECT 1;"); err != nil || r.Keeper != "" {
				t.Error("временный пользователь остался", r, err)
			}
			if got := one("SELECT COUNT(*) FROM mysql.user WHERE User LIKE 'gsp_import%'"); got != "[[0]]" {
				t.Error("пользователи", got)
			}
			// длинная команда больше одного куска чтения
			big := "INSERT INTO t VALUES (100,'" + strings.Repeat("x;y", 1<<20) + "');\nINSERT INTO t VALUES (101,'z');"
			if _, _, err := run(ImportSQL{}, big); err != nil {
				t.Error(ErrText(err)[:200])
			}
			if got := one("SELECT LENGTH(s) FROM gsp_test_dbx.t WHERE id IN (100,101)"); got != "[[3145728] [1]]" {
				t.Error("длинная команда", got)
			}
			return
		}
		must := func(q string) {
			t.Helper()
			if err := m.write(ctx, eng, "postgres", func(e execFn) error { _, err := e(q, nil); return err }); err != nil && !strings.Contains(q, "DROP") {
				t.Fatal(q, err)
			}
		}
		must("ALTER DATABASE gsp_test_dbx OWNER TO postgres")
		must("DROP ROLE IF EXISTS gsp_test_owner")
		must("CREATE ROLE gsp_test_owner LOGIN")
		must("ALTER DATABASE gsp_test_dbx OWNER TO gsp_test_owner")
		dump := "--\n-- PostgreSQL database dump\n--\n\n\\restrict abc\n\nSET statement_timeout = 0;\nSET some_future_setting = 0;\nSELECT pg_catalog.set_config('search_path', '', false);\nCREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;\nCOMMENT ON EXTENSION pg_trgm IS 'x';\nCREATE TABLE public.t (id integer NOT NULL, s text);\nALTER TABLE public.t OWNER TO postgres;\nCREATE FUNCTION public.f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$;\nCOPY public.t (id, s) FROM stdin;\n1\ta;b\n2\t\\N\n3\tстрока\\nвторая\n\\.\n\n\nCOPY public.t (id, s) FROM stdin;\n\\.\n\nALTER TABLE ONLY public.t ADD CONSTRAINT t_pkey PRIMARY KEY (id);\nGRANT ALL ON TABLE public.t TO postgres;\n\\unrestrict abc\n"
		r, out, err := run(ImportSQL{}, dump)
		if err != nil {
			t.Fatal(err, out)
		}
		if got := one("SELECT s FROM public.t ORDER BY id"); got != "[[a;b] [] [строка\nвторая]]" {
			t.Error("данные", got)
		}
		if got := one("SELECT tableowner FROM pg_tables WHERE tablename = 't'"); got != "[[gsp_test_owner]]" {
			t.Error("владелец", got, r)
		}
		for bad, want := range map[string]string{
			"\\! touch /tmp/gsp-evil\n":                 "psql",
			"CREATE TABLE q(a int);\n\\i /etc/passwd\n": "psql",
			"COPY public.t FROM PROGRAM 'id';":          "COPY",
			"COPY public.t (s) FROM '/etc/passwd';":     "COPY",
			"COPY public.t TO PROGRAM 'cat';":           "COPY",
			"RESET SESSION AUTHORIZATION; CREATE ROLE evil SUPERUSER; SELECT pg_read_file('/etc/passwd');": "permission denied",
			"CREATE EXTENSION file_fdw;":                                  "расширение",
			"COPY public.t (id, s) FROM stdin;\n9\tx\n":                   "обрываются",
			"COPY public.t (id, s) FROM stdin;\nмусор\tx\n\\.\nSELECT 1;": "строка 1",
			"SELECT 1;\nSELEC 2;":                                         "строка 2",
		} {
			if _, _, err := run(ImportSQL{}, bad); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %v", bad, err)
			}
		}
		if got := one("SELECT to_regclass('public.q') IS NULL, count(*) FROM public.t"); got != "[[t 3]]" {
			t.Error("откат", got)
		}
		rr, _, err := run(ImportSQL{Continue: true}, "INSERT INTO public.t VALUES (10,'a');\nCOPY public.t (id, s) FROM stdin;\nмусор\tx\n5\ty\n\\.\nINSERT INTO public.t VALUES (11,'b');")
		if err != nil || rr.Done != 2 || rr.Failed != 1 {
			t.Error("продолжать после ошибки", rr, err)
		}
		must("ALTER DATABASE gsp_test_dbx OWNER TO postgres")
		if _, out, err := run(ImportSQL{}, "SELECT 1;"); err != nil || !strings.Contains(out, "полные права") {
			t.Error("предупреждение о владельце", err, out)
		}
		_ = m.write(ctx, eng, "gsp_test_dbx", func(e execFn) error { _, err := e("DROP OWNED BY gsp_test_owner CASCADE", nil); return err })
		must("DROP ROLE IF EXISTS gsp_test_owner")
	})
}
