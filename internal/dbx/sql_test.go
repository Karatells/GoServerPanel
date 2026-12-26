package dbx

import (
	"reflect"
	"strings"
	"testing"
)

func testCols() []*Column {
	return []*Column{
		{Name: "id", Kind: kInt, base: "bigint"}, {Name: "na`me\"", Kind: kText, base: "text", Null: true, long: true},
		{Name: "price", Kind: kFloat}, {Name: "blob", Kind: kBin, long: true}, {Name: "j", Kind: kJSON, base: "json", long: true},
		{Name: "at", Kind: kDate},
	}
}

func TestQuote(t *testing.T) {
	if s := Quote(MySQL, "a`b"); s != "`a``b`" {
		t.Error(s)
	}
	if s := Quote(Postgres, `a"b`); s != `"a""b"` {
		t.Error(s)
	}
}

func TestCond(t *testing.T) {
	cases := []struct {
		c      Cond
		my, pg string
		args   []any
	}{
		{Cond{Col: "id", Op: "eq", Val: "9007199254740993"}, "t.`id` = 9007199254740993", `t."id" = $1`, []any{"9007199254740993"}},
		{Cond{Col: "id", Op: "ne", Val: "1"}, "NOT (t.`id` <=> 1)", `t."id" IS DISTINCT FROM $1`, []any{"1"}},
		{Cond{Col: "na`me\"", Op: "contains", Val: "50%_|"}, "t.`na``me\"` LIKE ? ESCAPE '|'", "t.\"na`me\"\"\"::text ILIKE $1 ESCAPE '|'", []any{"%50|%|_||%"}},
		{Cond{Col: "id", Op: "between", Val: "1", To: "2"}, "t.`id` BETWEEN 1 AND 2", `t."id" BETWEEN $1 AND $2`, []any{"1", "2"}},
		{Cond{Col: "id", Op: "in", In: []string{"1", "2"}}, "t.`id` IN (1, 2)", `t."id" IN ($1, $2)`, []any{"1", "2"}},
		{Cond{Col: "blob", Op: "eq", Val: "00ff"}, "t.`blob` = x'00ff'", `t."blob" = $1::bytea`, []any{[]byte{0, 255}}},
		{Cond{Col: "j", Op: "eq", Val: "{}"}, "CAST(t.`j` AS CHAR) = ?", `t."j"::text = $1`, []any{"{}"}},
		{Cond{Col: "at", Op: "null"}, "t.`at` IS NULL", `t."at" IS NULL`, nil},
	}
	for _, c := range cases {
		for eng, want := range map[string]string{MySQL: c.my, Postgres: c.pg} {
			b := &builder{engine: eng}
			if err := b.cond(colMap(testCols()), c.c); err != nil {
				t.Fatal(err)
			}
			if b.sb.String() != want {
				t.Errorf("%s: %s, нужно %s", eng, b.sb.String(), want)
			}
			if eng == Postgres && !reflect.DeepEqual(b.args, c.args) {
				t.Errorf("параметры %v, нужно %v", b.args, c.args)
			}
			if eng == MySQL && strings.Count(want, "?") != len(b.args) {
				t.Errorf("параметров %d: %s", len(b.args), want)
			}
		}
	}
	for _, c := range []Cond{
		{Col: "нет", Op: "eq"}, {Col: "id", Op: "eq", Val: "1 OR 1=1"}, {Col: "id", Op: "eq", Val: ""}, {Col: "id", Op: "drop"},
		{Col: "blob", Op: "eq", Val: "zz"}, {Col: "blob", Op: "contains", Val: "a"}, {Col: "id", Op: "in"},
	} {
		if err := (&builder{engine: MySQL}).cond(colMap(testCols()), c); err == nil {
			t.Errorf("принято %+v", c)
		}
	}
}

func TestSelectSQL(t *testing.T) {
	cols := []*Column{{Name: "id", Kind: kInt}, {Name: "at", Kind: kDate}}
	q := Query{Ref: Ref{DB: "d", Schema: "s", Name: "t"}, Limit: 50, Sort: []Sort{{Col: "at", Desc: true}},
		After: encKey([][]byte{[]byte("2026-01-01"), []byte("7")})}
	p, err := selectSQL(Postgres, q, cols, []string{"id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.b.sb.String(); !strings.HasSuffix(s, `WHERE ((t."at", t."id") < ($1, $2)) ORDER BY t."at" DESC, t."id" DESC LIMIT 51`) {
		t.Error(s)
	}
	p, err = selectSQL(MySQL, q, cols, []string{"id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.b.sb.String(); !strings.HasSuffix(s, "WHERE (t.`at` <= ? AND ((t.`at` < ?) OR (t.`at` = ? AND t.`id` < 7))) ORDER BY t.`at` DESC, t.`id` DESC LIMIT 51") {
		t.Error(s)
	}
	// по столбцу с NULL от строки к строке не перейти
	cols[1].Null = true
	if _, err = selectSQL(MySQL, q, cols, []string{"id"}, false); err == nil {
		t.Error("переход по столбцу с NULL")
	}
	q.After = "мусор"
	cols[1].Null = false
	if _, err = selectSQL(MySQL, q, cols, []string{"id"}, false); err == nil {
		t.Error("принята испорченная отметка")
	}
}

func TestEnumValues(t *testing.T) {
	if v := enumValues("enum('a','b''c','d,e','','ё')"); !reflect.DeepEqual(v, []string{"a", "b'c", "d,e", "", "ё"}) {
		t.Errorf("%q", v)
	}
}

func TestPickKey(t *testing.T) {
	cols := []*Column{{Name: "a"}, {Name: "b", Null: true}, {Name: "c"}}
	idx := []Index{{Unique: true, Cols: []IndexCol{{Name: "b"}}}, {Unique: true, Cols: []IndexCol{{Name: "c", Len: 5}}},
		{Unique: true, Where: "a > 0", Cols: []IndexCol{{Name: "a"}}}, {Unique: true, Cols: []IndexCol{{Name: "a"}, {Name: "c"}}}}
	if k := pickKey(cols, idx); !reflect.DeepEqual(k, []string{"a", "c"}) {
		t.Error(k)
	}
	if k := pickKey(cols, idx[:3]); len(k) != 0 {
		t.Error(k)
	}
}
