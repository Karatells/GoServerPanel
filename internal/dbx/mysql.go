package dbx

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var mySystem = map[string]bool{"mysql": true, "information_schema": true, "performance_schema": true, "sys": true}

func (m *Manager) isMaria(ctx context.Context) (bool, error) {
	r, err := m.strs(ctx, MySQL, "", "SELECT VERSION()")
	if err != nil {
		return false, err
	}
	return strings.Contains(strings.ToLower(r[0][0]), "maria"), nil
}

func (m *Manager) myDatabases(ctx context.Context) ([]Database, error) {
	rows, err := m.strs(ctx, MySQL, "", `SELECT s.SCHEMA_NAME, s.DEFAULT_COLLATION_NAME, COALESCE(t.sz, 0), COALESCE(t.n, 0)
FROM information_schema.SCHEMATA s LEFT JOIN (
  SELECT TABLE_SCHEMA d, SUM(COALESCE(DATA_LENGTH, 0) + COALESCE(INDEX_LENGTH, 0)) sz, COUNT(*) n FROM information_schema.TABLES
  WHERE TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'sys') GROUP BY TABLE_SCHEMA) t ON t.d = s.SCHEMA_NAME
ORDER BY s.SCHEMA_NAME`)
	if err != nil {
		return nil, err
	}
	out := make([]Database, 0, len(rows))
	for _, r := range rows {
		out = append(out, Database{Name: r[0], Collation: r[1], Size: atoi(r[2]), Tables: atoi(r[3]), System: mySystem[strings.ToLower(r[0])]})
	}
	return out, nil
}

func (m *Manager) myObjects(ctx context.Context, db string) ([]Object, error) {
	rows, err := m.strs(ctx, MySQL, "", `SELECT TABLE_NAME, TABLE_TYPE, COALESCE(TABLE_ROWS, -1), COALESCE(DATA_LENGTH, 0), COALESCE(INDEX_LENGTH, 0), COALESCE(ENGINE, ''), TABLE_COMMENT
FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME`, db)
	if err != nil {
		return nil, err
	}
	out := []Object{}
	for _, r := range rows {
		o := Object{Name: r[0], Type: "table", Rows: atoi(r[2]), Data: atoi(r[3]), Index: atoi(r[4]), Engine: r[5], Comment: r[6]}
		if strings.Contains(r[1], "VIEW") {
			o.Type, o.Rows, o.Comment = "view", -1, ""
		}
		out = append(out, o)
	}
	if len(rows) == 0 {
		x, err := m.strs(ctx, MySQL, "", "SELECT 1 FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", db)
		if err != nil {
			return nil, err
		}
		if len(x) == 0 {
			return nil, errors.New("такой базы нет")
		}
	}
	rows, err = m.strs(ctx, MySQL, "", `SELECT ROUTINE_NAME, LOWER(ROUTINE_TYPE), ROUTINE_COMMENT FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = ?
UNION ALL SELECT EVENT_NAME, 'event', EVENT_COMMENT FROM information_schema.EVENTS WHERE EVENT_SCHEMA = ? ORDER BY 1`, db, db)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, Object{Name: r[0], Type: r[1], Rows: -1, Comment: r[2]})
	}
	return out, nil
}

func myKind(t string) (kind string, long bool) {
	switch t {
	case "tinyint", "smallint", "mediumint", "int", "bigint", "year":
		return kInt, false
	case "decimal":
		return kDec, false
	case "float", "double":
		return kFloat, false
	case "bit":
		return kBit, false
	case "date", "time", "datetime", "timestamp":
		return kDate, false
	case "enum":
		return kEnum, false
	case "set":
		return kSet, false
	case "json":
		return kJSON, true
	case "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob", "vector":
		return kBin, true
	case "geometry", "point", "linestring", "polygon", "multipoint", "multilinestring", "multipolygon", "geometrycollection", "geomcollection":
		return kGeo, true
	case "char", "varchar", "tinytext", "text", "mediumtext", "longtext":
		return kText, true
	}
	return kOther, true // uuid, inet4, inet6
}

// enumValues разбирает enum('a','b”c').
func enumValues(t string) []string {
	i := strings.IndexByte(t, '(')
	if i < 0 {
		return nil
	}
	var out []string
	var cur strings.Builder
	in := false
	for s := t[i+1:]; s != ""; s = s[1:] {
		switch {
		case !in && s[0] == '\'':
			in = true
		case in && strings.HasPrefix(s, "''"):
			cur.WriteByte('\'')
			s = s[1:]
		case in && s[0] == '\'':
			in = false
			out = append(out, cur.String())
			cur.Reset()
		case in:
			cur.WriteByte(s[0])
		}
	}
	return out
}

func (m *Manager) myColumns(ctx context.Context, r Ref) ([]*Column, error) {
	var out []*Column
	err := m.query(ctx, MySQL, "", `SELECT COLUMN_NAME, COLUMN_TYPE, DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT, EXTRA, COLLATION_NAME, COLUMN_COMMENT, GENERATION_EXPRESSION, VERSION()
FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`, []any{r.DB, r.Name}, func(v [][]byte) error {
		c := &Column{Name: string(v[0]), Type: string(v[1]), base: strings.ToLower(string(v[2])), Null: string(v[3]) == "YES",
			Collation: string(v[6]), Comment: string(v[7]), Generated: string(v[8])}
		c.Kind, c.long = myKind(c.base)
		if c.Kind == kEnum || c.Kind == kSet {
			c.Values = enumValues(c.Type)
		}
		extra := string(v[5])
		maria := strings.Contains(strings.ToLower(string(v[9])), "maria")
		c.Stored = strings.Contains(extra, "STORED GENERATED")
		if !maria {
			c.Generated = myUnescape.Replace(c.Generated) // MySQL хранит выражение с экранированными кавычками
		}
		c.Auto = strings.Contains(extra, "auto_increment")
		if v[4] != nil {
			d := string(v[4])
			// MariaDB отдаёт готовое выражение, MySQL — строку без кавычек
			if !maria && strings.Contains(extra, "DEFAULT_GENERATED") {
				d = myUnescape.Replace(d)
			} else if !maria && !(numRe.MatchString(d) && dbNumeric(c.Kind)) && c.Kind != kBit {
				d = Literal(MySQL, d)
			}
			if !maria || d != "NULL" {
				c.Default = &d
			}
		}
		c.Extra = strings.TrimSpace(strings.NewReplacer("auto_increment", "", "DEFAULT_GENERATED", "", "STORED GENERATED", "", "VIRTUAL GENERATED", "").Replace(extra))
		out = append(out, c)
		return nil
	})
	return out, err
}

func (m *Manager) myIndexes(ctx context.Context, r Ref) ([]Index, error) {
	out := []Index{}
	rows, err := m.strs(ctx, MySQL, "", "SHOW INDEX FROM "+r.sql(MySQL))
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		if len(out) == 0 || out[len(out)-1].Name != v[2] {
			out = append(out, Index{Name: v[2], Primary: v[2] == "PRIMARY", Unique: v[1] == "0", Method: v[10], Comment: v[12]})
		}
		c := IndexCol{Name: v[4], Desc: v[5] == "D", Len: atoi(v[7])}
		if c.Name == "" && len(v) > 14 {
			c.Name, c.Expr = v[14], true
		}
		x := &out[len(out)-1]
		x.Cols = append(x.Cols, c)
	}
	return out, nil
}

// myFKs: out — ключи таблицы, иначе ключи других таблиц, которые ссылаются на неё.
func (m *Manager) myFKs(ctx context.Context, r Ref, out bool) ([]ForeignKey, error) {
	where := "k.TABLE_SCHEMA = ? AND k.TABLE_NAME = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL"
	if !out {
		where = "k.REFERENCED_TABLE_SCHEMA = ? AND k.REFERENCED_TABLE_NAME = ?"
	}
	rows, err := m.strs(ctx, MySQL, "", `SELECT k.CONSTRAINT_NAME, k.TABLE_SCHEMA, k.TABLE_NAME, k.COLUMN_NAME, k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME
FROM information_schema.KEY_COLUMN_USAGE k WHERE `+where+` ORDER BY k.TABLE_SCHEMA, k.TABLE_NAME, k.CONSTRAINT_NAME, k.ORDINAL_POSITION`, r.DB, r.Name)
	if err != nil {
		return nil, err
	}
	res, last := []ForeignKey{}, ""
	for _, v := range rows {
		if id := v[1] + "\x00" + v[2] + "\x00" + v[0]; id != last {
			last = id
			f := ForeignKey{Name: v[0], Ref: Ref{DB: v[4], Name: v[5]}}
			if !out {
				f.Ref = Ref{DB: v[1], Name: v[2]}
			}
			res = append(res, f)
		}
		f := &res[len(res)-1]
		if out {
			f.Cols, f.RefCols = append(f.Cols, v[3]), append(f.RefCols, v[6])
		} else {
			f.Cols, f.RefCols = append(f.Cols, v[6]), append(f.RefCols, v[3])
		}
	}
	if out && len(res) > 0 {
		rules, err := m.strs(ctx, MySQL, "", "SELECT CONSTRAINT_NAME, UPDATE_RULE, DELETE_RULE FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE CONSTRAINT_SCHEMA = ? AND TABLE_NAME = ?", r.DB, r.Name)
		if err != nil {
			return nil, err
		}
		for _, v := range rules {
			for i := range res {
				if res[i].Name == v[0] {
					res[i].OnUpdate, res[i].OnDelete = v[1], v[2]
				}
			}
		}
	}
	return res, nil
}

func (m *Manager) myTable(ctx context.Context, r Ref) (*Table, error) {
	rows, err := m.strs(ctx, MySQL, "", `SELECT TABLE_TYPE, COALESCE(ENGINE, ''), COALESCE(TABLE_ROWS, -1), COALESCE(DATA_LENGTH, 0), COALESCE(INDEX_LENGTH, 0), COALESCE(TABLE_COLLATION, ''), TABLE_COMMENT, COALESCE(CREATE_TIME, '')
FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`, r.DB, r.Name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("таблицы %s нет", r.Name)
	}
	v := rows[0]
	t := &Table{Ref: r, Type: "table", Engine: v[1], Rows: atoi(v[2]), Data: atoi(v[3]), Index: atoi(v[4]), Collation: v[5], Comment: v[6], Created: v[7],
		Indexes: []Index{}, FKs: []ForeignKey{}, Refs: []ForeignKey{}, Checks: []Named{}, Triggers: []Named{}}
	if t.Columns, err = m.myColumns(ctx, r); err != nil {
		return nil, err
	}
	if strings.Contains(v[0], "VIEW") {
		t.Type, t.Rows, t.Comment = "view", -1, ""
	}
	if def, err := m.strs(ctx, MySQL, "", "SHOW CREATE TABLE "+r.sql(MySQL)); err == nil && len(def) > 0 {
		t.Def = def[0][1]
		columnChecks(t)
	} else if ctx.Err() != nil {
		return nil, err
	}
	if t.Type == "view" {
		return t, nil
	}
	if t.Indexes, err = m.myIndexes(ctx, r); err != nil {
		return nil, err
	}
	if t.FKs, err = m.myFKs(ctx, r, true); err != nil {
		return nil, err
	}
	if t.Refs, err = m.myFKs(ctx, r, false); err != nil {
		return nil, err
	}
	maria, err := m.isMaria(ctx)
	if err != nil {
		return nil, err
	}
	join := ""
	if maria { // имя проверки в MariaDB уникально только внутри таблицы
		join = " AND c.TABLE_NAME = k.TABLE_NAME"
	}
	rows, err = m.strs(ctx, MySQL, "", `SELECT c.CONSTRAINT_NAME, c.CHECK_CLAUSE FROM information_schema.TABLE_CONSTRAINTS k
JOIN information_schema.CHECK_CONSTRAINTS c ON c.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND c.CONSTRAINT_NAME = k.CONSTRAINT_NAME`+join+`
WHERE k.TABLE_SCHEMA = ? AND k.TABLE_NAME = ? AND k.CONSTRAINT_TYPE = 'CHECK'`, r.DB, r.Name)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		if !maria {
			v[1] = myUnescape.Replace(v[1])
		}
		t.Checks = append(t.Checks, Named{Name: v[0], Def: v[1]})
	}
	rows, err = m.strs(ctx, MySQL, "", "SELECT TRIGGER_NAME, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA = ? AND EVENT_OBJECT_TABLE = ? ORDER BY ACTION_ORDER", r.DB, r.Name)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		t.Triggers = append(t.Triggers, Named{Name: v[0], Info: v[1] + " " + v[2], Def: v[3]})
	}
	return t, nil
}

func (m *Manager) myDefinition(ctx context.Context, typ string, r Ref) (string, error) {
	col := map[string]int{"procedure": 2, "function": 2, "event": 3}[typ]
	if col == 0 {
		return "", fmt.Errorf("неизвестный вид объекта %q", typ)
	}
	rows, err := m.strs(ctx, MySQL, "", "SHOW CREATE "+strings.ToUpper(typ)+" "+r.sql(MySQL))
	if err != nil {
		return "", err
	}
	if len(rows) == 0 || len(rows[0]) <= col {
		return "", errors.New("объект не найден")
	}
	return rows[0][col], nil
}

// myUnescape: MySQL 8 отдаёт выражения из information_schema с экранированными кавычками и чертами.
var myUnescape = strings.NewReplacer(`\\`, `\`, `\'`, `'`)

// columnChecks находит в CREATE TABLE проверки, записанные внутри столбцов: MariaDB так хранит, например, JSON.
func columnChecks(t *Table) {
	by := colMap(t.Columns)
	for _, l := range strings.Split(t.Def, "\n") {
		l = strings.TrimSuffix(strings.TrimSpace(l), ",")
		if !strings.HasPrefix(l, "`") {
			continue
		}
		toks := Split(MySQL, l)
		if len(toks) != 1 {
			continue
		}
		st := &toks[0]
		c := by[unquoteIdent(st.tok(0))]
		if c == nil {
			continue
		}
		depth := 0
		for i := range st.toks {
			switch st.tok(i) {
			case "(":
				depth++
			case ")":
				depth--
			}
			if depth > 0 || st.toks[i].kind != tkWord && st.toks[i].kind != tkHint {
				continue
			}
			switch w := st.word(i); {
			case w == "CHECK" && st.tok(i+1) == "(":
				c.Check = strings.TrimSpace(st.Text[st.toks[i+1].start:])
				c.Check = c.Check[1 : len(c.Check)-1]
			case w == "COMPRESSED", w == "ENCRYPTED", w == "COLUMN_FORMAT", w == "STORAGE", w == "SRID", strings.Contains(w, "SRID"), strings.Contains(w, "COLUMN_FORMAT"), w == "REF_SYSTEM_ID":
				c.exotic = w
			}
		}
	}
}

func dbNumeric(kind string) bool { return kind == kInt || kind == kDec || kind == kFloat }
