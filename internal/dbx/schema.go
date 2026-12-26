package dbx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Описание всей базы сразу (схема связей, конструктор, словарь) и поиск по всем таблицам.

type SchemaCol struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Null    bool   `json:"null,omitempty"`
	Key     bool   `json:"key,omitempty"` // входит в первичный ключ
	Default string `json:"default,omitempty"`
	Comment string `json:"comment,omitempty"`
}

type SchemaTable struct {
	Schema  string       `json:"schema,omitempty"`
	Name    string       `json:"name"`
	Type    string       `json:"type"`
	Comment string       `json:"comment,omitempty"`
	Rows    int64        `json:"rows"`
	Cols    []SchemaCol  `json:"cols"`
	FKs     []ForeignKey `json:"fks,omitempty"`
}

const schemaLimit = 50000 // столбцов

func (m *Manager) Schema(ctx context.Context, engine, db string) ([]*SchemaTable, error) {
	objs, err := m.Objects(ctx, engine, db)
	if err != nil {
		return nil, err
	}
	out, by := []*SchemaTable{}, map[[2]string]*SchemaTable{}
	for _, o := range objs {
		if !slices.Contains([]string{"table", "view", "matview", "foreign"}, o.Type) {
			continue
		}
		t := &SchemaTable{Schema: o.Schema, Name: o.Name, Type: o.Type, Comment: o.Comment, Rows: o.Rows, Cols: []SchemaCol{}}
		out = append(out, t)
		by[[2]string{o.Schema, o.Name}] = t
	}
	cols, fks := `SELECT '', TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE = 'YES', COLUMN_KEY = 'PRI', CASE WHEN COLUMN_DEFAULT IS NULL OR COLUMN_DEFAULT = 'NULL' THEN IF(EXTRA LIKE '%auto_increment%', 'auto_increment', '') ELSE COLUMN_DEFAULT END, COLUMN_COMMENT FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME, ORDINAL_POSITION LIMIT `+strconv.Itoa(schemaLimit),
		`SELECT '', k.TABLE_NAME, k.CONSTRAINT_NAME, k.COLUMN_NAME, k.REFERENCED_TABLE_SCHEMA, '', k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k WHERE k.TABLE_SCHEMA = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL ORDER BY k.TABLE_NAME, k.CONSTRAINT_NAME, k.ORDINAL_POSITION`
	args := []any{db}
	if engine == Postgres {
		args = nil
		cols = `SELECT n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod), (NOT a.attnotnull)::int, COALESCE(a.attnum = ANY(x.indkey), false)::int, CASE WHEN a.attidentity <> '' THEN 'identity' ELSE COALESCE(pg_get_expr(d.adbin, d.adrelid), '') END, COALESCE(col_description(c.oid, a.attnum), '')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_index x ON x.indrelid = c.oid AND x.indisprimary LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
WHERE c.relkind IN ('r','v','m','f','p') AND ` + pgUserNS + ` ORDER BY 1, 2, a.attnum LIMIT ` + strconv.Itoa(schemaLimit)
		fks = `SELECT n.nspname, c.relname, k.conname, a1.attname, current_database(), n2.nspname, c2.relname, a2.attname, k.oid FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_class c2 ON c2.oid = k.confrelid JOIN pg_namespace n2 ON n2.oid = c2.relnamespace
CROSS JOIN LATERAL unnest(k.conkey, k.confkey) WITH ORDINALITY u(a, b, n) JOIN pg_attribute a1 ON a1.attrelid = k.conrelid AND a1.attnum = u.a JOIN pg_attribute a2 ON a2.attrelid = k.confrelid AND a2.attnum = u.b
WHERE k.contype = 'f' AND k.conparentid = 0 ORDER BY 1, 2, 3, k.oid, u.n`
	}
	rows, err := m.strs(ctx, engine, db, cols, args...)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if t := by[[2]string{r[0], r[1]}]; t != nil {
			t.Cols = append(t.Cols, SchemaCol{Name: r[2], Type: r[3], Null: r[4] == "1", Key: r[5] == "1", Default: r[6], Comment: r[7]})
		}
	}
	if rows, err = m.strs(ctx, engine, db, fks, args...); err != nil {
		return nil, err
	}
	last := ""
	for _, r := range rows {
		t := by[[2]string{r[0], r[1]}]
		if t == nil {
			continue
		}
		if id := r[0] + "\x00" + r[1] + "\x00" + r[8]; id != last {
			last = id
			t.FKs = append(t.FKs, ForeignKey{Name: r[2], Ref: Ref{DB: r[4], Schema: r[5], Name: r[6]}})
		}
		f := &t.FKs[len(t.FKs)-1]
		f.Cols, f.RefCols = append(f.Cols, r[3]), append(f.RefCols, r[7])
	}
	return out, nil
}

// ---------- поиск ----------

type Search struct {
	DB     string `json:"db"`
	Text   string `json:"text"`
	Exact  bool   `json:"exact"`  // значение целиком
	Tables []Ref  `json:"tables"` // пусто — все
}

// Hit — событие поиска: ход (T = table), находка (hit), пропуск таблицы (skip), конец (done).
type Hit struct {
	T      string      `json:"t"`
	Schema string      `json:"schema,omitempty"`
	Name   string      `json:"name,omitempty"`
	Type   string      `json:"type,omitempty"`
	N      int         `json:"n,omitempty"`
	Of     int         `json:"of,omitempty"`
	Cols   []string    `json:"cols,omitempty"` // где искать, чтобы открыть находки
	Rows   [][]HitCell `json:"rows,omitempty"`
	More   bool        `json:"more,omitempty"`
	Error  string      `json:"error,omitempty"`
}

type HitCell struct {
	Col  string `json:"col"`
	Text string `json:"text"`
}

const (
	hitRows  = 20
	hitWide  = 160
	hitTable = 20 * time.Second
)

var numLike = regexp.MustCompile(`^[\d.,:+\- ]+$`)

// Search проходит таблицы от маленьких к большим и сообщает о находках по мере работы.
func (m *Manager) Search(ctx context.Context, engine string, s Search, emit func(Hit) error) error {
	if s.Text = strings.TrimSpace(s.Text); s.Text == "" || len(s.Text) > 1000 || strings.ContainsRune(s.Text, 0) {
		return errors.New("введите, что искать")
	}
	list, err := m.Objects(ctx, engine, s.DB)
	if err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(o Object) bool {
		if o.Type != "table" && o.Type != "matview" {
			return true
		}
		return len(s.Tables) > 0 && !slices.ContainsFunc(s.Tables, func(r Ref) bool { return r.Name == o.Name && r.Schema == o.Schema })
	})
	sort.SliceStable(list, func(i, j int) bool { return list[i].Data < list[j].Data })
	for i, o := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		h := Hit{T: "table", Schema: o.Schema, Name: o.Name, Type: o.Type, N: i + 1, Of: len(list)}
		if err := emit(h); err != nil {
			return err
		}
		err := m.searchTable(ctx, engine, s, Ref{DB: s.DB, Schema: o.Schema, Name: o.Name}, &h)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case err != nil:
			h.T, h.Error = "skip", ErrText(err)
			if errors.Is(err, context.DeadlineExceeded) {
				h.Error = fmt.Sprintf("таблица слишком большая: не прочитана за %d с", int(hitTable.Seconds()))
			}
		case len(h.Rows) > 0:
			h.T = "hit"
		default:
			continue
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return emit(Hit{T: "done", Of: len(list)})
}

func (m *Manager) searchTable(ctx context.Context, engine string, s Search, r Ref, h *Hit) error {
	ctx, cancel := context.WithTimeout(ctx, hitTable)
	defer cancel()
	cols, _, err := m.base(ctx, engine, r)
	if err != nil {
		return err
	}
	num := numLike.MatchString(s.Text)
	var in []*Column
	for _, c := range cols {
		switch c.Kind {
		case kBin, kGeo, kBit:
			continue
		case kInt, kDec, kFloat, kDate:
			if !num {
				continue
			}
		}
		in = append(in, c)
	}
	if len(in) == 0 {
		return nil
	}
	b := &builder{engine: engine}
	like := s.Text
	if !s.Exact {
		like = "%" + likeEsc.Replace(s.Text) + "%"
	}
	match := func(c *Column) {
		b.w("(", b.col(c, true))
		switch {
		case s.Exact:
			b.w(" = ")
			b.arg(like)
		case engine == Postgres:
			b.w(" ILIKE ")
			b.arg(like)
			b.w(" ESCAPE '|'")
		default:
			b.w(" LIKE ")
			b.arg(like)
			b.w(" ESCAPE '|'")
		}
		b.w(")")
	}
	b.w("SELECT ")
	for i, c := range in {
		if i > 0 {
			b.w(", ")
		}
		x := b.col(c, true)
		b.w("CASE WHEN ")
		match(c)
		// кусок значения вокруг находки
		if engine == Postgres {
			b.w(" THEN substr(", x, ", GREATEST(1, strpos(lower(", x, "), lower(")
			b.arg(s.Text)
			b.w("::text)) - 40), ", strconv.Itoa(hitWide), ") END")
		} else {
			b.w(" THEN SUBSTRING(", x, ", GREATEST(1, LOCATE(")
			b.arg(s.Text)
			b.w(", ", x, ") - 40), ", strconv.Itoa(hitWide), ") END")
		}
	}
	b.w(" FROM ", r.sql(engine), " t WHERE ")
	for i, c := range in {
		if i > 0 {
			b.w(" OR ")
		}
		match(c)
	}
	b.w(" LIMIT ", strconv.Itoa(hitRows+1))
	seen := map[string]bool{}
	return m.query(ctx, engine, r.DB, b.sb.String(), b.args, func(v [][]byte) error {
		if len(h.Rows) == hitRows {
			h.More = true
			return nil
		}
		row := []HitCell{}
		for i, x := range v {
			if x == nil {
				continue
			}
			t := string(x)
			if !utf8.ValidString(t) {
				t = strings.ToValidUTF8(t, "·")
			}
			row = append(row, HitCell{in[i].Name, t})
			if !seen[in[i].Name] {
				seen[in[i].Name] = true
				h.Cols = append(h.Cols, in[i].Name)
			}
		}
		h.Rows = append(h.Rows, row)
		return nil
	})
}
