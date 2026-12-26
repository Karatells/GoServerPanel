package dbx

import (
	"reflect"
	"strings"
	"testing"
)

func texts(l []Stmt) []string {
	out := []string{}
	for _, s := range l {
		out = append(out, s.Text)
	}
	return out
}

func TestSplit(t *testing.T) {
	proc := "CREATE PROCEDURE p()\nBEGIN\n  DECLARE i INT DEFAULT 0;\n  IF i > 0 THEN SELECT 1; END IF;\n  WHILE i < 2 DO SET i = i + 1; END WHILE;\n  SELECT CASE WHEN i THEN 'a;b' ELSE 'c' END;\n  CASE i WHEN 1 THEN SELECT 2; END CASE;\nEND"
	cases := []struct {
		eng, in string
		want    []string
	}{
		{MySQL, "", []string{}},
		{MySQL, " ;; ; -- пусто\n", []string{}},
		{MySQL, "SELECT 1; SELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{MySQL, "SELECT ';', \"a;\", `b;`, 'it''s;', 'x\\';'; SELECT 2;", []string{"SELECT ';', \"a;\", `b;`, 'it''s;', 'x\\';'", "SELECT 2"}},
		{MySQL, "-- первый;\nSELECT 1 # хвост;\n; /* ; */ SELECT 2 /* ; */;", []string{"SELECT 1", "SELECT 2"}},
		{MySQL, "SELECT 5--1; SELECT 2", []string{"SELECT 5--1", "SELECT 2"}},
		{MySQL, "/*!40101 SET NAMES utf8 */; SELECT 1", []string{"/*!40101 SET NAMES utf8 */", "SELECT 1"}},
		{MySQL, "DELIMITER $$\nCREATE TRIGGER t BEFORE INSERT ON a FOR EACH ROW BEGIN SET NEW.x=1; END$$\nDELIMITER ;\nSELECT 1;", []string{"CREATE TRIGGER t BEFORE INSERT ON a FOR EACH ROW BEGIN SET NEW.x=1; END", "SELECT 1"}},
		{MySQL, "delimiter //\nSELECT 1//\nSELECT 2 //", []string{"SELECT 1", "SELECT 2"}},
		{MySQL, proc + ";\nSELECT 1;", []string{proc, "SELECT 1"}},
		{MySQL, "BEGIN; UPDATE a SET b=1; END; SELECT 1", []string{"BEGIN", "UPDATE a SET b=1", "END", "SELECT 1"}},
		{MySQL, "CREATE TABLE a (event int); SELECT 1", []string{"CREATE TABLE a (event int)", "SELECT 1"}},
		{Postgres, "SELECT 'a\\'; SELECT 2", []string{"SELECT 'a\\'", "SELECT 2"}},
		{Postgres, "SELECT E'a\\';'; SELECT 2", []string{"SELECT E'a\\';'", "SELECT 2"}},
		{Postgres, "DO $$ BEGIN a; END $$; SELECT $q$;$$;$q$, $1; SELECT a$b;", []string{"DO $$ BEGIN a; END $$", "SELECT $q$;$$;$q$, $1", "SELECT a$b"}},
		{Postgres, "/* a /* ; */ ; */ SELECT 1; --x;\nSELECT \"a;\"", []string{"SELECT 1", "SELECT \"a;\""}},
		{Postgres, "CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END; SELECT 1", []string{"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END", "SELECT 1"}},
		{Postgres, "BEGIN; SELECT 1; END;", []string{"BEGIN", "SELECT 1", "END"}},
		{Postgres, "SELECT 'не закрыта; SELECT 1", []string{"SELECT 'не закрыта; SELECT 1"}},
	}
	for _, c := range cases {
		if got := texts(Split(c.eng, c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %q\n got %q\nwant %q", c.eng, c.in, got, c.want)
		}
	}
	l := Split(MySQL, "\nSELECT 1;\n\n-- x\nSELECT\n2;SELECT 3")
	if l[0].Line != 2 || l[1].Line != 5 || l[2].Line != 6 {
		t.Errorf("строки: %d %d %d", l[0].Line, l[1].Line, l[2].Line)
	}
	text := "SELECT 'я'; SELECT 2;\n\nSELECT 3"
	l = Split(MySQL, text)
	for cur, want := range map[int]string{0: "SELECT 'я'", 11: "SELECT 'я'", 12: "SELECT 2", 22: "SELECT 2", 23: "SELECT 3", 99: "SELECT 3"} {
		if s := At(text, l, cur); s.Text != want {
			t.Errorf("курсор %d: %q", cur, s.Text)
		}
	}
}

// Чтение порциями любого размера должно давать то же, что и чтение целиком.
func TestSplitStream(t *testing.T) {
	src := map[string]string{
		MySQL:    "-- c;\nSELECT ';', 'a\\'b' /* ; */ ;\nDELIMITER $$\nCREATE PROCEDURE p() BEGIN IF 1 THEN SELECT 1; END IF; END$$\nDELIMITER ;\n/*!40101 SET a=1 */;INSERT INTO `t;` VALUES (1,'x''y;'),(2,\"z\"); SELECT 1",
		Postgres: "DO $x$ a; $$ ; $x$; SELECT E'\\';' ; /* /* ; */ */ CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END; SELECT \"a\"\";\"",
	}
	for eng, s := range src {
		want := texts(Split(eng, s))
		for size := 1; size < 40; size++ {
			sp, got, pos, have := newSplitter(eng), []string{}, 0, 0
			for {
				st, ok, more := sp.next([]byte(s[:have]), pos, have == len(s))
				if more {
					have = min(len(s), have+size)
					continue
				}
				if !ok {
					break
				}
				got = append(got, st.Text)
				pos = st.end
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s порция %d\n got %q\nwant %q", eng, size, got, want)
			}
		}
	}
}

func TestDanger(t *testing.T) {
	for q, want := range map[string]bool{
		"DELETE FROM a": true, "DELETE FROM a WHERE id=1": false, "UPDATE a SET b=(SELECT 1 WHERE 1)": true, "update a set b=1 where 1": false,
		"SELECT * FROM a FOR UPDATE": false, "TRUNCATE a": true, "DROP TABLE a": true, "DROP TEMPORARY TABLE a": false, "ALTER TABLE a DROP COLUMN b": true,
		"ALTER TABLE a ADD b int": false, "WITH x AS (SELECT 1 WHERE 1) DELETE FROM a": true, "WITH x AS (SELECT 1) SELECT 1": false, "INSERT INTO a VALUES (1) ON CONFLICT DO UPDATE SET b=1": false, "SELECT 'DROP TABLE a'": false,
	} {
		if got := Split(Postgres, q)[0].Danger() != ""; got != want {
			t.Errorf("%s: %v", q, got)
		}
	}
}

func TestParams(t *testing.T) {
	s := Split(Postgres, "SELECT a::int, b[1:n], ':no', :id FROM t WHERE x = :name AND y = :id -- :c")[0]
	if got := s.Params(); !reflect.DeepEqual(got, []string{"id", "name"}) {
		t.Errorf("%q", got)
	}
	b, err := s.Bind(Postgres, map[string]string{"id": "5", "name": "O'k"})
	if err != nil || !strings.Contains(b.Text, "'5' FROM t WHERE x = 'O''k' AND y = '5'") {
		t.Errorf("%q %v", b.Text, err)
	}
	m := Split(MySQL, "SELECT :a, :b, :c, :d LIMIT :a")[0]
	b, err = m.Bind(MySQL, map[string]string{"a": "5", "b": "'5'", "c": "null", "d": `\' OR 1=1; -- `})
	if err != nil || b.Text != `SELECT 5, '5', NULL, '\\'' OR 1=1; -- ' LIMIT 5` {
		t.Errorf("%q %v", b.Text, err)
	}
	if _, err := m.Bind(MySQL, nil); err == nil {
		t.Error("пропущенный параметр")
	}
}

func TestCheckExpr(t *testing.T) {
	for q, ok := range map[string]bool{"a = 1": true, "a IN (1,2) OR b LIKE '%)%'": true, "1) OR (1": false, "a = 1; DROP": false, "a = 'x": false, "a /* ": false, "a = 1 -- x": true, "": false, "-- x": false, "(a": false} {
		if (checkExpr(MySQL, q) == nil) != ok {
			t.Errorf("%q", q)
		}
	}
}

func TestStmtTable(t *testing.T) {
	for q, want := range map[string]*source{
		"SELECT * FROM a": {Ref{Name: "a"}, []string{"*"}},
		"select o.id, o.*, upper(x) FROM s.Orders AS o WHERE 1 LIMIT 3": {Ref{Schema: "s", Name: "orders"}, []string{"id", "*", ""}},
		`SELECT "Id", b c, b FROM "My ""T""" ORDER BY 1`:                {Ref{Name: `My "T"`}, []string{"Id", "", "b"}},
		"SELECT * FROM a, b":                    nil,
		"SELECT * FROM a JOIN b ON 1":           nil,
		"SELECT * FROM a x, b":                  nil,
		"SELECT DISTINCT a FROM b":              nil,
		"SELECT * FROM f(1)":                    nil,
		"SELECT * FROM (SELECT 1) x":            nil,
		"SELECT * FROM a UNION SELECT * FROM b": nil,
		"SELECT 1":                              nil,
		"SELECT b.id FROM a":                    nil,
		"WITH a AS (SELECT 1) SELECT * FROM a":  nil,
	} {
		s := Split(Postgres, q)[0]
		if got := s.table(Postgres); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", q, got)
		}
	}
}

func FuzzSplit(f *testing.F) {
	for _, s := range []string{"SELECT 1;", "DELIMITER $$\na$$", "$a$ ; $a$", "/*!", "'\\", "E'", "CREATE PROCEDURE BEGIN END"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, e := range []string{MySQL, Postgres} {
			at := 0
			for _, st := range Split(e, s) {
				if st.from < at || st.end <= st.from || st.Text == "" {
					t.Fatalf("границы: %+v", st)
				}
				at = st.end
				st.Danger()
				st.Params()
				st.table(e)
			}
			_ = checkExpr(e, s)
		}
	})
}
