package dbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

type ddlRun struct {
	t   *testing.T
	m   *Manager
	eng string
}

func (r ddlRun) plan(d DDL) *Plan {
	r.t.Helper()
	p, err := r.m.PlanDDL(context.Background(), r.eng, d)
	if err != nil {
		r.t.Fatalf("%s: %v", d.Op, err)
	}
	return p
}

func (r ddlRun) try(d DDL) (string, error) {
	r.t.Helper()
	// план и выполнение получают одинаковое, но отдельное намерение, как из браузера
	b, _ := json.Marshal(d)
	var d2 DDL
	_ = json.Unmarshal(b, &d2)
	p, p2 := r.plan(d), r.plan(d2)
	if p.Print != p2.Print {
		r.t.Error(d.Op, "один и тот же план с разными отпечатками")
	}
	var out bytes.Buffer
	err := r.m.RunPlan(context.Background(), r.eng, d2, p2, &out)
	if d.Name != "" && strings.HasPrefix(d.Name, "ex") { // чтение после изменения не должно спотыкаться о старый план запроса
		if _, e := r.m.Rows(context.Background(), r.eng, Query{Ref: d.Ref, Limit: 5}); e != nil {
			r.t.Error("чтение после изменения:", e)
		}
	}
	return out.String(), err
}

func (r ddlRun) do(d DDL) string {
	r.t.Helper()
	out, err := r.try(d)
	if err != nil {
		r.t.Fatalf("%s: %s\n%s", d.Op, ErrText(err), out)
	}
	return out
}

func (r ddlRun) table(ref Ref) *Table {
	r.t.Helper()
	x, err := r.m.Table(context.Background(), r.eng, ref)
	if err != nil {
		r.t.Fatal(err)
	}
	return x
}

func (r ddlRun) rows(q string) [][]string {
	r.t.Helper()
	x, err := r.m.strs(context.Background(), r.eng, "gsp_test_dbx", q)
	if err != nil {
		r.t.Fatal(q, err)
	}
	return x
}

func clone(c *Column) *Column { x := *c; return &x }

// Столбцы со всеми видами значений по умолчанию: правка комментария не должна менять ничего другого.
var myExotic = []string{
	"CREATE TABLE ex (id INT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY, a VARCHAR(20) NOT NULL DEFAULT 'it''s', b VARCHAR(20) DEFAULT '5', c INT DEFAULT 5, d DECIMAL(8,2) NOT NULL DEFAULT 1.50," +
		" e TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP, f DATETIME(3) NULL DEFAULT CURRENT_TIMESTAMP(3), g VARCHAR(10) DEFAULT '', h ENUM('a','b''c','d,e') DEFAULT 'b''c'," +
		" i VARCHAR(30) CHARACTER SET latin1 COLLATE latin1_swedish_ci DEFAULT 'x', j INT GENERATED ALWAYS AS (c * 2) VIRTUAL, k VARCHAR(40) GENERATED ALWAYS AS (CONCAT(a, 'q''z')) STORED, l VARCHAR(40) DEFAULT (CONCAT('a', 'b''c'))," +
		" m TIMESTAMP NULL DEFAULT NULL, n BIT(3) DEFAULT b'101', o TEXT, p JSON, q VARCHAR(20) DEFAULT 'back\\\\slash', r TINYINT(1) NOT NULL DEFAULT 0) COMMENT='т'",
	"INSERT INTO ex (a, c) VALUES ('one', 1), ('two', 2)",
}

var pgExotic = []string{
	"CREATE TYPE mood AS ENUM ('ok', 'it''s')",
	"CREATE TABLE ex (id serial PRIMARY KEY, a varchar(20) NOT NULL DEFAULT 'it''s', b varchar(20) DEFAULT '5', c int DEFAULT 5, d numeric(8,2) NOT NULL DEFAULT 1.50, e timestamptz NOT NULL DEFAULT now()," +
		" f timestamp(3) DEFAULT CURRENT_TIMESTAMP(3), g text DEFAULT '', h mood DEFAULT 'it''s', i text COLLATE \"C\" DEFAULT 'x', k text GENERATED ALWAYS AS (upper(a::text || 'q''z')) STORED, l int[] DEFAULT '{1,2}', m jsonb DEFAULT '{\"a\": 1}', n int GENERATED ALWAYS AS IDENTITY, o bit(3) DEFAULT B'101')",
	"INSERT INTO ex (a, c) VALUES ('one', 1), ('two', 2)",
}

func TestDDLColumns(t *testing.T) {
	each(t, myExotic, pgExotic, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		r := ddlRun{t, m, eng}
		ex := ref("ex")
		before := r.table(ex)
		var ch []ColChange
		for _, c := range before.Columns {
			n := clone(c)
			n.Comment = "заметка 'к' " + c.Name
			ch = append(ch, ColChange{Old: c.Name, Col: n})
		}
		r.do(DDL{Op: "alter", Ref: ex, Changes: ch})
		after := r.table(ex)
		for i, c := range after.Columns {
			if want := ch[i].Col; !sameCol(c, want) {
				a, _ := json.Marshal(want)
				b, _ := json.Marshal(c)
				t.Errorf("столбец изменился:\n%s\n%s", a, b)
			}
		}
		// те же столбцы без изменений — менять нечего
		ch = nil
		for _, c := range after.Columns {
			ch = append(ch, ColChange{Old: c.Name, Col: clone(c)})
		}
		if p, err := m.PlanDDL(context.Background(), eng, DDL{Op: "alter", Ref: ex, Changes: ch}); err == nil {
			t.Error("лишние команды:", p.SQL)
		}
		// создание таблицы из прочитанных столбцов даёт такую же таблицу
		var cols []*Column
		for _, c := range after.Columns {
			n := clone(c)
			if eng == Postgres && n.Auto && n.Extra == "" { // serial: счётчик принадлежит исходной таблице
				n.Default = nil
			}
			cols = append(cols, n)
		}
		r.do(DDL{Op: "create", Ref: ref("ex2"), Columns: cols, Primary: &[]string{"id"}, Set: map[string]string{"comment": "копия"}})
		two := r.table(ref("ex2"))
		for i, c := range two.Columns {
			if eng == Postgres && c.Name == "id" {
				continue
			}
			if !sameCol(c, after.Columns[i]) {
				a, _ := json.Marshal(after.Columns[i])
				b, _ := json.Marshal(c)
				t.Errorf("создан другой столбец:\n%s\n%s", a, b)
			}
		}
		if two.Comment != "копия" {
			t.Error("комментарий", two.Comment)
		}

		// переименование, новый столбец, удаление и смена типа одной командой
		by := colMap(after.Columns)
		a := clone(by["b"])
		a.Name, a.Type = "bb", "varchar(50)"
		first := ""
		c := clone(by["c"])
		c.Type, c.Null = "bigint", false
		if eng == Postgres {
			c.Type = "bigint"
		}
		nc := &Column{Name: "новый", Type: "int", Null: false, Default: sp("7"), Comment: "к"}
		r.do(DDL{Op: "alter", Ref: ex, Changes: []ColChange{{Old: "b", Col: a}, {Old: "g", Drop: true}, {Old: "c", Col: c}, {Col: nc, After: &first}}})
		x := r.table(ex)
		by = colMap(x.Columns)
		if by["bb"] == nil || by["b"] != nil || by["g"] != nil || by["новый"] == nil || by["c"].Null || !strings.HasPrefix(by["c"].Type, "bigint") || by["bb"].Comment != a.Comment {
			t.Error("правка столбцов", by)
		}
		if eng == MySQL && x.Columns[0].Name != "новый" {
			t.Error("порядок столбцов")
		}
		if got := r.rows("SELECT " + Quote(eng, "новый") + ", c FROM " + ex.sql(eng) + " ORDER BY id"); got[0][0] != "7" || got[1][1] != "2" {
			t.Error("данные", got)
		}
	})
}

func TestDDLObjects(t *testing.T) {
	my := []string{
		"CREATE TABLE cat (id INT PRIMARY KEY, name VARCHAR(50)) ENGINE=InnoDB",
		"CREATE TABLE item (id INT AUTO_INCREMENT PRIMARY KEY, cat_id INT, name VARCHAR(50), price DECIMAL(8,2), body TEXT) ENGINE=InnoDB",
		"INSERT INTO cat VALUES (1, 'один'), (2, 'два')",
		"INSERT INTO item (cat_id, name, price) VALUES (1, 'a', 1), (1, 'a', 2), (NULL, NULL, 3)",
		"CREATE PROCEDURE p1(IN a INT) SELECT a",
		"CREATE TRIGGER tr BEFORE INSERT ON item FOR EACH ROW SET NEW.price = COALESCE(NEW.price, 1)",
	}
	pg := []string{
		"CREATE TABLE cat (id int PRIMARY KEY, name varchar(50))",
		"CREATE TABLE item (id serial PRIMARY KEY, cat_id int, name varchar(50), price numeric(8,2), body text)",
		"INSERT INTO cat VALUES (1, 'один'), (2, 'два')",
		"INSERT INTO item (cat_id, name, price) VALUES (1, 'a', 1), (1, 'a', 2), (NULL, NULL, 3)",
		"CREATE FUNCTION f1(a int) RETURNS int LANGUAGE sql AS 'SELECT a'",
		"CREATE FUNCTION trf() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'",
		"CREATE TRIGGER tr BEFORE INSERT ON item FOR EACH ROW EXECUTE FUNCTION trf()",
	}
	each(t, my, pg, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		r := ddlRun{t, m, eng}
		item := ref("item")
		fail := func(d DDL, want string) {
			t.Helper()
			if _, err := m.PlanDDL(context.Background(), eng, d); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: ожидалась ошибка %q, а получено %v", d.Op, want, err)
			}
		}
		warned := func(d DDL, want string) {
			t.Helper()
			if p := r.plan(d); !strings.Contains(strings.Join(p.Warn, "\n"), want) {
				t.Errorf("%s: нет предупреждения %q: %v", d.Op, want, p.Warn)
			}
		}
		// индексы
		r.do(DDL{Op: "index_add", Ref: item, Index: &Index{Name: "i1", Cols: []IndexCol{{Name: "name"}, {Name: "price", Desc: true}}}})
		uq := DDL{Op: "index_add", Ref: item, Index: &Index{Name: "u1", Unique: true, Cols: []IndexCol{{Name: "name"}}}}
		warned(uq, "повторяющиеся")
		if _, err := r.try(uq); err == nil {
			t.Error("уникальный индекс поверх повторов создан")
		}
		if eng == MySQL {
			r.do(DDL{Op: "index_add", Ref: item, Index: &Index{Name: "ft", Method: "fulltext", Cols: []IndexCol{{Name: "body"}}}})
			r.do(DDL{Op: "index_add", Ref: item, Index: &Index{Name: "px", Cols: []IndexCol{{Name: "body", Len: 20}}}})
		} else {
			r.do(DDL{Op: "index_add", Ref: item, Online: true, Index: &Index{Name: "part", Where: "price > 1", Cols: []IndexCol{{Name: "lower(name)", Expr: true}}}})
			r.do(DDL{Op: "index_drop", Ref: item, Online: true, Item: "part"})
		}
		r.do(DDL{Op: "index_drop", Ref: item, Item: "i1"})
		fail(DDL{Op: "index_drop", Ref: item, Item: "i1"}, "уже нет")

		// внешний ключ
		fk := &ForeignKey{Name: "fk1", Cols: []string{"cat_id"}, Ref: ref("cat"), RefCols: []string{"id"}, OnDelete: "SET NULL"}
		r.do(DDL{Op: "fk_add", Ref: item, FK: fk})
		if x := r.table(item); len(x.FKs) != 1 || x.FKs[0].OnDelete != "SET NULL" {
			t.Error("ключ", x.FKs)
		}
		warned(DDL{Op: "truncate", Ref: ref("cat")}, "ссылаются")
		if _, err := r.try(DDL{Op: "drop", Type: "table", Ref: ref("cat")}); err == nil {
			t.Error("таблица, на которую ссылаются, удалена")
		}
		r.do(DDL{Op: "fk_drop", Ref: item, Item: "fk1"})
		bad := &ForeignKey{Cols: []string{"id"}, Ref: ref("cat"), RefCols: []string{"id"}}
		warned(DDL{Op: "fk_add", Ref: item, FK: bad}, "в никуда (1)")
		warned(DDL{Op: "fk_add", Ref: item, FK: &ForeignKey{Cols: []string{"name"}, Ref: ref("cat"), RefCols: []string{"id"}}}, "Типы не совпадают")

		// проверки
		warned(DDL{Op: "check_add", Ref: item, Item: "ch", Expr: "price > 2"}, "не проходят")
		r.do(DDL{Op: "check_add", Ref: item, Item: "ch", Expr: "price > 0"})
		r.do(DDL{Op: "check_drop", Ref: item, Item: "ch"})
		fail(DDL{Op: "check_add", Ref: item, Expr: "price > 0) , ADD COLUMN z int, CHECK (1=1"}, "")
		fail(DDL{Op: "check_add", Ref: item, Expr: "price > 0, 1"}, "запятая")
		fail(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "z", Type: "int, DROP COLUMN name", Null: true}}}}, "тип")
		fail(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "z", Type: "int); DROP TABLE item", Null: true}}}}, "тип")
		fail(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "z", Type: "int", Null: true, Default: sp("1, DROP COLUMN name")}}}}, "запятая")
		fail(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "z", Type: "int", Null: true, Default: sp("1 -- x")}}}}, "")
		fail(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "name", Type: "int"}}}}, "уже есть")

		// NULL под NOT NULL и длина
		nn := clone(colMap(r.table(item).Columns)["name"])
		nn.Null, nn.Type = false, "varchar(0)"
		warned(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Old: "name", Col: nn}}}, "есть NULL")
		warned(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Old: "name", Col: nn}}}, "длиннее 0")

		// первичный ключ
		r.do(DDL{Op: "alter", Ref: ref("cat"), Primary: &[]string{"id", "title"}, Changes: []ColChange{{Old: "name", Col: &Column{Name: "title", Type: "varchar(50)"}}}})
		fail(DDL{Op: "alter", Ref: ref("cat"), Primary: &[]string{"нет"}}, "нет столбца")

		// устаревший план
		p := r.plan(DDL{Op: "index_add", Ref: item, Index: &Index{Name: "s", Cols: []IndexCol{{Name: "price"}}}})
		r.do(DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "zz", Type: "int", Null: true}}}})
		if p2 := r.plan(DDL{Op: "index_add", Ref: item, Index: &Index{Name: "s", Cols: []IndexCol{{Name: "price"}}}}); p.Print == p2.Print {
			t.Error("структура изменилась, а отпечаток тот же")
		}
		for d, raw := range map[string]bool{"5": false, "'a'": false, "now()": false, "pg_read_file('/etc/passwd')": true, "LOAD_FILE('/x')": true} {
			typ := "text"
			if d == "5" {
				typ = "int"
			}
			if p, err := m.PlanDDL(context.Background(), eng, DDL{Op: "alter", Ref: item, Changes: []ColChange{{Col: &Column{Name: "z", Type: typ, Null: true, Default: sp(d)}}}}); err != nil || p.Raw != raw {
				t.Error("пароль для выражения", d, err)
			}
		}

		// копия, переименование, очистка, удаление
		r.do(DDL{Op: "copy", Ref: item, To: Ref{Name: "item2"}, Data: true})
		if x := r.rows("SELECT COUNT(*) FROM item2"); x[0][0] != "3" {
			t.Error("копия", x)
		}
		if eng == Postgres { // номера копии не зависят от исходной таблицы
			if d := *colMap(r.table(ref("item2")).Columns)["id"].Default; !strings.Contains(d, "item2_id_seq") {
				t.Error("счётчик", d)
			}
		}
		r.do(DDL{Op: "truncate", Ref: ref("item2")})
		r.do(DDL{Op: "rename", Type: "table", Ref: ref("item2"), To: Ref{Name: "item 3"}})
		r.do(DDL{Op: "drop", Type: "table", Ref: ref("item 3")})

		// обслуживание
		for k := range maints[eng] {
			r.do(DDL{Op: "maint", Ref: item, Item: k})
		}

		// код
		code := func(d DDL) error { t.Helper(); d.Op = "code"; _, err := r.try(d); return err }
		if err := code(DDL{Type: "view", Ref: Ref{DB: item.DB, Schema: item.Schema}, SQL: "CREATE VIEW v1 AS SELECT id FROM item"}); err != nil {
			t.Error(err)
		}
		if err := code(DDL{Type: "view", Ref: ref("v1"), SQL: "CREATE OR REPLACE VIEW v1 AS SELECT id, name FROM item"}); err != nil {
			t.Error(err)
		}
		fail(DDL{Op: "code", Type: "view", Ref: ref("v1"), SQL: "DROP TABLE item"}, "CREATE VIEW")
		fail(DDL{Op: "code", Type: "view", Ref: ref("v1"), SQL: "CREATE VIEW v2 AS SELECT 1; DROP TABLE item"}, "одна команда")
		if eng == MySQL {
			if err := code(DDL{Type: "procedure", Ref: ref("p1"), SQL: "CREATE PROCEDURE p1(IN a INT) BEGIN SELECT a + 1; END"}); err != nil {
				t.Error(err)
			}
			if err := code(DDL{Type: "procedure", Ref: ref("p1"), SQL: "CREATE PROCEDURE p1(IN a INT) BEGIN SELEC a; END"}); err == nil {
				t.Error("ошибка в теле не замечена")
			}
			if x := r.rows("SHOW CREATE PROCEDURE p1"); !strings.Contains(x[0][2], "a + 1") {
				t.Error("прежняя процедура не вернулась", x)
			}
			if err := code(DDL{Type: "trigger", Ref: item, Item: "tr", SQL: "CREATE TRIGGER tr BEFORE INSERT ON nope FOR EACH ROW SET @a = 1"}); err == nil {
				t.Error("триггер на несуществующей таблице")
			}
			if x := r.table(item); len(x.Triggers) != 1 {
				t.Error("триггер не вернулся")
			}
			r.do(DDL{Op: "options", Ref: item, Set: map[string]string{"engine": "MyISAM", "collation": "utf8mb4_bin", "comment": "о'к", "auto_increment": "100"}})
			if x := r.table(item); x.Engine != "MyISAM" || x.Collation != "utf8mb4_bin" || x.Comment != "о'к" {
				t.Error("свойства", x.Engine, x.Collation, x.Comment)
			}
			r.do(DDL{Op: "db_options", Ref: Ref{DB: item.DB}, Set: map[string]string{"collation": "utf8mb4_unicode_ci"}})
			r.do(DDL{Op: "drop", Type: "procedure", Ref: ref("p1")})
			r.do(DDL{Op: "drop", Type: "trigger", Ref: item, Item: "tr"})
			return
		}
		// PostgreSQL: ошибка в середине ничего не оставляет
		if err := code(DDL{Type: "trigger", Ref: item, Item: "tr", SQL: "CREATE TRIGGER tr BEFORE INSERT ON nope FOR EACH ROW EXECUTE FUNCTION trf()"}); err == nil {
			t.Error("триггер на несуществующей таблице")
		}
		if x := r.table(item); len(x.Triggers) != 1 {
			t.Error("откат не сработал")
		}
		r.do(DDL{Op: "toggle", Type: "trigger", Ref: item, Item: "tr", Set: map[string]string{"on": "0"}})
		r.do(DDL{Op: "options", Ref: item, Set: map[string]string{"comment": "о'к", "owner": "postgres"}})
		db := Ref{DB: item.DB}
		r.do(DDL{Op: "schema_create", Ref: db, To: Ref{Schema: "s 1"}})
		r.do(DDL{Op: "move", Type: "table", Ref: item, To: Ref{Schema: "s 1"}})
		r.do(DDL{Op: "schema_rename", Ref: Ref{DB: item.DB, Schema: "s 1"}, To: Ref{Schema: "s2"}})
		if _, err := r.try(DDL{Op: "drop", Type: "schema", Ref: Ref{DB: item.DB, Schema: "s2"}}); err == nil {
			t.Error("непустая схема удалена без CASCADE")
		}
		r.do(DDL{Op: "drop", Type: "schema", Cascade: true, Ref: Ref{DB: item.DB, Schema: "s2"}})
		r.do(DDL{Op: "sequence", Item: "new", Ref: ref("sq"), Set: map[string]string{"start": "5", "step": "2"}})
		r.do(DDL{Op: "sequence", Ref: ref("sq"), Set: map[string]string{"next": "50"}})
		if x := r.rows("SELECT last_value FROM sq"); x[0][0] != "50" {
			t.Error("последовательность", x)
		}
		r.do(DDL{Op: "enum", Item: "new", Ref: ref("mood"), Values: []string{"ok", "it's"}})
		r.do(DDL{Op: "enum", Item: "add", Ref: ref("mood"), Values: []string{"new"}, Set: map[string]string{"before": "ok"}})
		r.do(DDL{Op: "enum", Item: "rename", Ref: ref("mood"), Set: map[string]string{"from": "ok", "to": "fine"}})
		var l []string
		for _, x := range r.rows("SELECT unnest(enum_range(NULL::mood))::text") {
			l = append(l, x[0])
		}
		if !slices.Equal(l, []string{"new", "fine", "it's"}) {
			t.Error("перечисление", l)
		}
		id := r.rows("SELECT oid FROM pg_proc WHERE proname = 'f1'")[0][0]
		r.do(DDL{Op: "drop", Type: "function", Ref: ref("f1"), ID: id})
	})
}

// Большая таблица: без перестройки, где можно; перестройка только с согласия; отмена не оставляет следов.
func TestDDLBig(t *testing.T) {
	each(t, nil, nil, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		big := Ref{DB: "gsp_test_big", Name: "events"}
		if eng == Postgres {
			big.Schema = "public"
		}
		if x, err := m.Table(context.Background(), eng, big); err != nil || x.Rows <= bigTable {
			t.Skip("нет gsp_test_big.events")
		}
		r := ddlRun{t, m, eng}
		start := time.Now()
		r.do(DDL{Op: "alter", Ref: big, Changes: []ColChange{{Col: &Column{Name: "zz", Type: "int", Null: true}}}})
		r.do(DDL{Op: "alter", Ref: big, Changes: []ColChange{{Old: "zz", Drop: true}}})
		if d := time.Since(start); d > 5*time.Second {
			t.Error("столбец добавлялся с перестройкой", d)
		}
		if eng == MySQL {
			c := clone(r.table(big).Columns[0])
			c.Type = "decimal(20,0)"
			c.Auto = false
			if _, err := r.try(DDL{Op: "alter", Ref: big, Changes: []ColChange{{Old: c.Name, Col: c}}}); !errors.Is(err, ErrRebuild) {
				t.Error("перестройка без согласия:", err)
			}
		}
		d := DDL{Op: "index_add", Ref: big, Index: &Index{Name: "zz_cancel", Cols: []IndexCol{{Name: r.table(big).Columns[1].Name}}}}
		p := r.plan(d)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start = time.Now()
		if err := m.RunPlan(ctx, eng, d, p, io.Discard); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 15*time.Second {
			t.Error("отмена", err, time.Since(start))
		}
		for _, i := range r.table(big).Indexes {
			if i.Name == "zz_cancel" {
				t.Error("индекс остался")
			}
		}
	})
}
