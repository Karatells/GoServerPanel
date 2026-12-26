package dbx

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (m *Manager) pgDatabases(ctx context.Context) ([]Database, error) {
	rows, err := m.strs(ctx, Postgres, "", `SELECT datname, datcollate, pg_database_size(oid), pg_get_userbyid(datdba) FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname`)
	if err != nil {
		return nil, err
	}
	out := make([]Database, 0, len(rows))
	for _, r := range rows {
		out = append(out, Database{Name: r[0], Collation: r[1], Size: atoi(r[2]), Tables: -1, Owner: r[3], System: r[0] == "postgres"})
	}
	return out, nil
}

const pgUserNS = `n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'`

var pgRel = map[string]string{"r": "table", "p": "table", "v": "view", "m": "matview", "f": "foreign", "S": "sequence"}

func (m *Manager) pgObjects(ctx context.Context, db string) ([]Object, error) {
	if db == "" {
		return nil, errors.New("не указана база")
	}
	// Объекты расширений (PostGIS и подобных) не показываются: их сотни, и меняет их только само расширение.
	rows, err := m.strs(ctx, Postgres, db, `SELECT n.nspname, c.relname, c.relkind::text, c.reltuples::bigint,
  CASE WHEN c.relkind IN ('r','m') THEN pg_table_size(c.oid) ELSE 0 END, CASE WHEN c.relkind IN ('r','m') THEN pg_indexes_size(c.oid) ELSE 0 END,
  COALESCE(obj_description(c.oid, 'pg_class'), '')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','v','m','f','S') AND `+pgUserNS+`
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	out := []Object{}
	for _, r := range rows {
		o := Object{Schema: r[0], Name: r[1], Type: pgRel[r[2]], Rows: atoi(r[3]), Data: atoi(r[4]), Index: atoi(r[5]), Comment: r[6]}
		if o.Type == "view" || o.Type == "sequence" {
			o.Rows = -1
		}
		out = append(out, o)
	}
	rows, err = m.strs(ctx, Postgres, db, `SELECT n.nspname, p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', CASE p.prokind WHEN 'p' THEN 'procedure' ELSE 'function' END, p.oid, COALESCE(obj_description(p.oid, 'pg_proc'), '')
FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE p.prokind <> 'a' AND `+pgUserNS+` AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, Object{Schema: r[0], Name: r[1], Type: r[2], ID: r[3], Rows: -1, Comment: r[4]})
	}
	rows, err = m.strs(ctx, Postgres, db, `SELECT n.nspname, t.typname, COALESCE(obj_description(t.oid, 'pg_type'), '') FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
WHERE t.typtype = 'e' AND `+pgUserNS+` AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e') ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, Object{Schema: r[0], Name: r[1], Type: "enum", Rows: -1, Comment: r[2]})
	}
	// пустые схемы тоже нужны в дереве
	rows, err = m.strs(ctx, Postgres, db, `SELECT n.nspname FROM pg_namespace n WHERE `+pgUserNS+` ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, Object{Schema: r[0], Type: "schema", Rows: -1})
	}
	return out, nil
}

func pgKind(base, cat string) (kind string, long bool) {
	switch base {
	case "smallint", "integer", "bigint", "oid":
		return kInt, false
	case "numeric":
		return kDec, true // numeric без точности бывает на тысячи цифр
	case "real", "double precision":
		return kFloat, false
	case "boolean":
		return kBool, false
	case "bytea":
		return kBin, true
	case "json", "jsonb":
		return kJSON, true
	case "uuid", "interval", "money", "inet", "cidr", "macaddr":
		return kOther, false
	}
	switch cat {
	case "D":
		return kDate, false
	case "E":
		return kEnum, false
	case "S":
		return kText, true
	case "G":
		return kGeo, true
	}
	return kOther, true
}

const pgFind = `FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = $1 AND c.relname = $2`

func (m *Manager) pgColumns(ctx context.Context, r Ref) ([]*Column, error) {
	var out []*Column
	err := m.query(ctx, Postgres, r.DB, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), format_type(b.oid, NULL), b.typcategory::text, NOT a.attnotnull,
  pg_get_expr(d.adbin, d.adrelid), a.attidentity::text, a.attgenerated::text, COALESCE(co.collname, ''), COALESCE(col_description(c.oid, a.attnum), ''),
  (SELECT string_agg(e.enumlabel, E'\x01' ORDER BY e.enumsortorder) FROM pg_enum e WHERE e.enumtypid = b.oid)
`+pgFind+`
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
JOIN pg_type t ON t.oid = a.atttypid
JOIN pg_type b ON b.oid = CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.oid END
LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
LEFT JOIN pg_collation co ON co.oid = a.attcollation AND a.attcollation <> t.typcollation
ORDER BY a.attnum`, []any{r.Schema, r.Name}, func(v [][]byte) error {
		c := &Column{Name: string(v[0]), Type: string(v[1]), base: string(v[2]), Null: string(v[4]) == "t", Collation: string(v[8]), Comment: string(v[9])}
		c.Kind, c.long = pgKind(c.base, string(v[3]))
		if v[5] != nil {
			d := string(v[5])
			if len(v[7]) > 0 {
				c.Generated = d
			} else {
				c.Default = &d
				c.Auto = strings.HasPrefix(d, "nextval(")
			}
		}
		if len(v[6]) > 0 {
			c.Auto = true
			c.Extra = map[string]string{"a": "IDENTITY ALWAYS", "d": "IDENTITY"}[string(v[6])]
		}
		if v[10] != nil {
			c.Values = strings.Split(string(v[10]), "\x01")
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

func (m *Manager) pgIndexes(ctx context.Context, r Ref) ([]Index, error) {
	rows, err := m.strs(ctx, Postgres, r.DB, `SELECT i.relname, x.indisprimary, x.indisunique AND x.indisvalid AND x.indimmediate, am.amname, COALESCE(pg_get_expr(x.indpred, x.indrelid, true), ''),
  CASE WHEN i.relkind = 'i' THEN pg_relation_size(i.oid) ELSE 0 END, COALESCE(obj_description(i.oid, 'pg_class'), ''),
  COALESCE(a.attname, pg_get_indexdef(i.oid, k.n::int, true)), a.attname IS NULL, (x.indoption[k.n - 1] & 1) = 1
`+pgFind+`
JOIN pg_index x ON x.indrelid = c.oid JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_am am ON am.oid = i.relam
CROSS JOIN LATERAL generate_series(1, x.indnkeyatts) k(n)
LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = x.indkey[k.n - 1] AND a.attnum > 0
ORDER BY x.indisprimary DESC, i.relname, k.n`, r.Schema, r.Name)
	if err != nil {
		return nil, err
	}
	out := []Index{}
	for _, v := range rows {
		if len(out) == 0 || out[len(out)-1].Name != v[0] {
			out = append(out, Index{Name: v[0], Primary: v[1] == "t", Unique: v[2] == "t", Method: v[3], Where: v[4], Size: atoi(v[5]), Comment: v[6]})
		}
		x := &out[len(out)-1]
		x.Cols = append(x.Cols, IndexCol{Name: v[7], Expr: v[8] == "t", Desc: v[9] == "t"})
	}
	return out, nil
}

var pgRule = map[string]string{"a": "NO ACTION", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}

func (m *Manager) pgFKs(ctx context.Context, r Ref, out bool) ([]ForeignKey, error) {
	on := "k.conrelid = c.oid"
	other := "k.confrelid"
	if !out {
		on, other = "k.confrelid = c.oid", "k.conrelid"
	}
	// conparentid: ключи разделов повторяют ключ главной таблицы
	rows, err := m.strs(ctx, Postgres, r.DB, `SELECT k.conname, n2.nspname, c2.relname, a1.attname, a2.attname, k.confupdtype::text, k.confdeltype::text, k.oid
`+pgFind+`
JOIN pg_constraint k ON k.contype = 'f' AND k.conparentid = 0 AND `+on+`
JOIN pg_class c2 ON c2.oid = `+other+` JOIN pg_namespace n2 ON n2.oid = c2.relnamespace
CROSS JOIN LATERAL unnest(k.conkey, k.confkey) WITH ORDINALITY u(a, b, n)
JOIN pg_attribute a1 ON a1.attrelid = k.conrelid AND a1.attnum = u.a
JOIN pg_attribute a2 ON a2.attrelid = k.confrelid AND a2.attnum = u.b
ORDER BY n2.nspname, c2.relname, k.conname, k.oid, u.n`, r.Schema, r.Name)
	if err != nil {
		return nil, err
	}
	res, last := []ForeignKey{}, ""
	for _, v := range rows {
		if v[7] != last {
			last = v[7]
			res = append(res, ForeignKey{Name: v[0], Ref: Ref{DB: r.DB, Schema: v[1], Name: v[2]}, OnUpdate: pgRule[v[5]], OnDelete: pgRule[v[6]]})
		}
		f := &res[len(res)-1]
		if out {
			f.Cols, f.RefCols = append(f.Cols, v[3]), append(f.RefCols, v[4])
		} else {
			f.Cols, f.RefCols = append(f.Cols, v[4]), append(f.RefCols, v[3])
		}
	}
	return res, nil
}

func (m *Manager) pgTable(ctx context.Context, r Ref) (*Table, error) {
	rows, err := m.strs(ctx, Postgres, r.DB, `SELECT c.relkind::text, c.reltuples::bigint, CASE WHEN c.relkind IN ('r','m') THEN pg_table_size(c.oid) ELSE 0 END, CASE WHEN c.relkind IN ('r','m') THEN pg_indexes_size(c.oid) ELSE 0 END,
  COALESCE(obj_description(c.oid, 'pg_class'), ''), CASE WHEN c.relkind IN ('v','m') THEN pg_get_viewdef(c.oid, true) ELSE '' END `+pgFind+` WHERE c.relkind IN ('r','p','v','m','f')`, r.Schema, r.Name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("таблицы %s нет", r.Name)
	}
	v := rows[0]
	t := &Table{Ref: r, Type: pgRel[v[0]], Rows: atoi(v[1]), Data: atoi(v[2]), Index: atoi(v[3]), Comment: v[4], Def: v[5],
		FKs: []ForeignKey{}, Refs: []ForeignKey{}, Checks: []Named{}, Triggers: []Named{}}
	if t.Type == "view" {
		t.Rows = -1
	}
	if t.Columns, err = m.pgColumns(ctx, r); err != nil {
		return nil, err
	}
	if t.Indexes, err = m.pgIndexes(ctx, r); err != nil {
		return nil, err
	}
	if t.FKs, err = m.pgFKs(ctx, r, true); err != nil {
		return nil, err
	}
	if t.Refs, err = m.pgFKs(ctx, r, false); err != nil {
		return nil, err
	}
	rows, err = m.strs(ctx, Postgres, r.DB, `SELECT k.conname, pg_get_constraintdef(k.oid, true) `+pgFind+` JOIN pg_constraint k ON k.conrelid = c.oid AND k.contype IN ('c','x') ORDER BY 1`, r.Schema, r.Name)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		t.Checks = append(t.Checks, Named{Name: v[0], Def: v[1]})
	}
	rows, err = m.strs(ctx, Postgres, r.DB, `SELECT g.tgname, CASE g.tgenabled WHEN 'D' THEN 'отключён' ELSE '' END, pg_get_triggerdef(g.oid, true) `+pgFind+` JOIN pg_trigger g ON g.tgrelid = c.oid AND NOT g.tgisinternal ORDER BY 1`, r.Schema, r.Name)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		t.Triggers = append(t.Triggers, Named{Name: v[0], Info: v[1], Def: v[2]})
	}
	return t, nil
}

func (m *Manager) pgDefinition(ctx context.Context, typ, id string, r Ref) (string, error) {
	switch typ {
	case "procedure", "function":
		rows, err := m.strs(ctx, Postgres, r.DB, "SELECT pg_get_functiondef(oid) FROM pg_proc WHERE oid = $1::oid AND prokind <> 'a'", id)
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "", errors.New("объект не найден")
		}
		return rows[0][0], nil
	case "enum":
		rows, err := m.strs(ctx, Postgres, r.DB, "SELECT e.enumlabel FROM pg_enum e JOIN pg_type t ON t.oid = e.enumtypid JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = $1 AND t.typname = $2 ORDER BY e.enumsortorder", r.Schema, r.Name)
		if err != nil {
			return "", err
		}
		l := make([]string, len(rows))
		for i, v := range rows {
			l[i] = "\n  " + Literal(Postgres, v[0])
		}
		return "CREATE TYPE " + r.sql(Postgres) + " AS ENUM (" + strings.Join(l, ",") + "\n);", nil
	case "sequence":
		rows, err := m.strs(ctx, Postgres, r.DB, `SELECT data_type::text, start_value, min_value, max_value, increment_by, cycle, cache_size, COALESCE(last_value::text, 'ещё не использовалась') FROM pg_sequences WHERE schemaname = $1 AND sequencename = $2`, r.Schema, r.Name)
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "", errors.New("объект не найден")
		}
		v := rows[0]
		cyc := "NO CYCLE"
		if v[5] == "t" {
			cyc = "CYCLE"
		}
		return fmt.Sprintf("-- последнее значение: %s\nCREATE SEQUENCE %s\n  AS %s\n  START WITH %s\n  INCREMENT BY %s\n  MINVALUE %s\n  MAXVALUE %s\n  CACHE %s\n  %s;", v[7], r.sql(Postgres), v[0], v[1], v[4], v[2], v[3], v[6], cyc), nil
	}
	return "", fmt.Errorf("неизвестный вид объекта %q", typ)
}
