package dbx

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Database — строка списка баз.
type Database struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Tables    int64  `json:"tables"` // -1: неизвестно, пока база не открыта
	Collation string `json:"collation"`
	Owner     string `json:"owner,omitempty"`
	System    bool   `json:"system,omitempty"`
}

// Object — объект базы: table, view, matview, foreign, procedure, function, event, sequence.
type Object struct {
	Schema  string `json:"schema,omitempty"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	ID      string `json:"id,omitempty"` // процедура PostgreSQL: у одного имени бывает несколько вариантов
	Rows    int64  `json:"rows"`         // оценка; -1: неизвестно
	Data    int64  `json:"data"`
	Index   int64  `json:"index"`
	Engine  string `json:"engine,omitempty"`
	Comment string `json:"comment,omitempty"`
}

type Column struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Kind      string   `json:"kind"`
	Null      bool     `json:"null"`
	Default   *string  `json:"default"` // выражение SQL
	Auto      bool     `json:"auto,omitempty"`
	Generated string   `json:"generated,omitempty"`
	Stored    bool     `json:"stored,omitempty"` // вычисляемый столбец хранится, а не считается при чтении
	Extra     string   `json:"extra,omitempty"`
	Check     string   `json:"check,omitempty"` // проверка внутри столбца, только MariaDB
	Collation string   `json:"collation,omitempty"`
	Comment   string   `json:"comment,omitempty"`
	Values    []string `json:"values,omitempty"` // ENUM и SET
	base      string
	exotic    string // свойство, которое панель не умеет переносить при изменении столбца
	long      bool   // значение может быть длинным, читаем начало
}

type IndexCol struct {
	Name string `json:"name"` // столбец или выражение
	Expr bool   `json:"expr,omitempty"`
	Desc bool   `json:"desc,omitempty"`
	Ops  string `json:"ops,omitempty"` // класс операторов PostgreSQL; только при создании
	Len  int64  `json:"len,omitempty"`
}

type Index struct {
	Name    string     `json:"name"`
	Primary bool       `json:"primary,omitempty"`
	Unique  bool       `json:"unique,omitempty"`
	Method  string     `json:"method"`
	Cols    []IndexCol `json:"cols"`
	Where   string     `json:"where,omitempty"`
	Size    int64      `json:"size,omitempty"`
	Comment string     `json:"comment,omitempty"`
}

// ForeignKey: в Table.Refs Ref — таблица, которая ссылается на эту.
type ForeignKey struct {
	Name     string   `json:"name"`
	Cols     []string `json:"cols"`
	Ref      Ref      `json:"ref"`
	RefCols  []string `json:"ref_cols"`
	OnUpdate string   `json:"on_update,omitempty"`
	OnDelete string   `json:"on_delete,omitempty"`
}

type Named struct {
	Name string `json:"name"`
	Info string `json:"info,omitempty"`
	Def  string `json:"def"`
}

type Table struct {
	Ref
	Type      string       `json:"type"`
	Engine    string       `json:"engine,omitempty"`
	Rows      int64        `json:"rows"`
	Data      int64        `json:"data"`
	Index     int64        `json:"index"`
	Collation string       `json:"collation,omitempty"`
	Comment   string       `json:"comment,omitempty"`
	Created   string       `json:"created,omitempty"`
	Columns   []*Column    `json:"columns"`
	Indexes   []Index      `json:"indexes"`
	FKs       []ForeignKey `json:"fks"`
	Refs      []ForeignKey `json:"refs"`
	Checks    []Named      `json:"checks"`
	Triggers  []Named      `json:"triggers"`
	Def       string       `json:"def,omitempty"`
	Key       []string     `json:"key"` // столбцы, по которым строка находится однозначно
}

func atoi(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, _ := strconv.ParseFloat(s, 64)
		return int64(f)
	}
	return n
}

func (m *Manager) checkEngine(engine string) error {
	if engine != MySQL && engine != Postgres {
		return fmt.Errorf("неизвестная СУБД %q", engine)
	}
	return nil
}

// Databases — все базы сервера, системные помечены.
func (m *Manager) Databases(ctx context.Context, engine string) ([]Database, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	if engine == MySQL {
		return m.myDatabases(ctx)
	}
	return m.pgDatabases(ctx)
}

// Objects — содержимое базы.
func (m *Manager) Objects(ctx context.Context, engine, db string) ([]Object, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	if engine == MySQL {
		return m.myObjects(ctx, db)
	}
	return m.pgObjects(ctx, db)
}

// Table — структура таблицы или представления.
func (m *Manager) Table(ctx context.Context, engine string, r Ref) (*Table, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	if err := r.check(engine); err != nil {
		return nil, err
	}
	var t *Table
	var err error
	if engine == MySQL {
		t, err = m.myTable(ctx, r)
	} else {
		t, err = m.pgTable(ctx, r)
	}
	if err != nil {
		return nil, err
	}
	t.Key = pickKey(t.Columns, t.Indexes)
	return t, nil
}

// Definition — текст процедуры, события или свойства последовательности.
func (m *Manager) Definition(ctx context.Context, engine, typ, id string, r Ref) (string, error) {
	if err := m.checkEngine(engine); err != nil {
		return "", err
	}
	if err := r.check(engine); err != nil {
		return "", err
	}
	if engine == MySQL {
		return m.myDefinition(ctx, typ, r)
	}
	return m.pgDefinition(ctx, typ, id, r)
}

// TableCols — имена столбцов таблицы для подсказок.
type TableCols struct {
	Schema string   `json:"s,omitempty"`
	Table  string   `json:"t"`
	Cols   []string `json:"c"`
}

// Names возвращает столбцы всех таблиц базы, но не более 50 000.
func (m *Manager) Names(ctx context.Context, engine, db string) ([]TableCols, error) {
	q, args := "SELECT '', TABLE_NAME, COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME, ORDINAL_POSITION LIMIT 50000", []any{db}
	if engine == Postgres {
		q, args = `SELECT n.nspname, c.relname, a.attname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
WHERE c.relkind IN ('r','v','m','f','p') AND `+pgUserNS+` ORDER BY 1, 2, a.attnum LIMIT 50000`, nil
	}
	out := []TableCols{}
	err := m.query(ctx, engine, db, q, args, func(v [][]byte) error {
		s, t := string(v[0]), string(v[1])
		if n := len(out); n == 0 || out[n-1].Table != t || out[n-1].Schema != s {
			out = append(out, TableCols{Schema: s, Table: t})
		}
		x := &out[len(out)-1]
		x.Cols = append(x.Cols, string(v[2]))
		return nil
	})
	return out, err
}

// base — столбцы и ключ: минимум, нужный для чтения строк.
func (m *Manager) base(ctx context.Context, engine string, r Ref) (cols []*Column, key []string, err error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, nil, err
	}
	if err := r.check(engine); err != nil {
		return nil, nil, err
	}
	var idx []Index
	if engine == MySQL {
		if cols, err = m.myColumns(ctx, r); err == nil {
			idx, err = m.myIndexes(ctx, r)
		}
	} else {
		if cols, err = m.pgColumns(ctx, r); err == nil {
			idx, err = m.pgIndexes(ctx, r)
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if len(cols) == 0 {
		return nil, nil, fmt.Errorf("таблицы %s нет", r.Name)
	}
	return cols, pickKey(cols, idx), nil
}

// pickKey: первичный ключ, иначе уникальный индекс без NULL, без условий и частичных длин.
func pickKey(cols []*Column, idx []Index) []string {
	by := colMap(cols)
	best := []string{}
	for _, x := range idx {
		if !x.Unique || x.Where != "" {
			continue
		}
		names, ok := []string{}, true
		for _, c := range x.Cols {
			col := by[c.Name]
			if c.Expr || c.Len > 0 || col == nil || col.Null {
				ok = false
				break
			}
			names = append(names, c.Name)
		}
		if !ok || len(names) == 0 {
			continue
		}
		if x.Primary {
			return names
		}
		if len(best) == 0 || len(names) < len(best) {
			best = names
		}
	}
	return best
}

func colMap(cols []*Column) map[string]*Column {
	out := make(map[string]*Column, len(cols))
	for _, c := range cols {
		out[c.Name] = c
	}
	return out
}

func strOr(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

// Choices — из чего выбирать при создании таблиц и настройке базы.
type Choices struct {
	Engines    []string    `json:"engines,omitempty"`
	Collations []string    `json:"collations,omitempty"`
	Roles      []string    `json:"roles,omitempty"`
	Extensions []Extension `json:"extensions,omitempty"`
}

type Extension struct {
	Name      string `json:"name"`
	Version   string `json:"version"`   // доступная
	Installed string `json:"installed"` // пусто — не подключено
	Comment   string `json:"comment"`
}

func (m *Manager) Choices(ctx context.Context, engine, db string) (*Choices, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	c := &Choices{}
	col := func(dst *[]string, q string) error {
		rows, err := m.strs(ctx, engine, db, q)
		for _, r := range rows {
			*dst = append(*dst, r[0])
		}
		return err
	}
	if engine == MySQL {
		if err := col(&c.Engines, "SELECT ENGINE FROM information_schema.ENGINES WHERE SUPPORT IN ('YES','DEFAULT') AND ENGINE NOT IN ('PERFORMANCE_SCHEMA','SEQUENCE','BLACKHOLE','FEDERATED','ndbcluster','ndbinfo') ORDER BY SUPPORT = 'DEFAULT' DESC, ENGINE"); err != nil {
			return nil, err
		}
		// в новых MariaDB часть сопоставлений указана без кодировки: их полное имя — в соседней таблице
		q := "SELECT COLLATION_NAME FROM information_schema.COLLATIONS WHERE CHARACTER_SET_NAME IS NOT NULL ORDER BY CHARACTER_SET_NAME <> 'utf8mb4', COLLATION_NAME"
		if maria, err := m.isMaria(ctx); err != nil {
			return nil, err
		} else if maria {
			if rows, err := m.strs(ctx, engine, "", "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = 'information_schema' AND TABLE_NAME = 'COLLATION_CHARACTER_SET_APPLICABILITY' AND COLUMN_NAME = 'FULL_COLLATION_NAME'"); err == nil && len(rows) > 0 && rows[0][0] == "1" {
				q = "SELECT FULL_COLLATION_NAME FROM information_schema.COLLATION_CHARACTER_SET_APPLICABILITY ORDER BY CHARACTER_SET_NAME <> 'utf8mb4', FULL_COLLATION_NAME"
			}
		}
		return c, col(&c.Collations, q)
	}
	if err := col(&c.Roles, "SELECT rolname FROM pg_roles WHERE rolname NOT LIKE 'pg\\_%' ORDER BY rolname"); err != nil {
		return nil, err
	}
	if err := col(&c.Collations, "SELECT DISTINCT collname FROM pg_collation WHERE collnamespace = 'pg_catalog'::regnamespace AND collencoding IN (-1, (SELECT encoding FROM pg_database WHERE datname = current_database())) AND collname <> 'default' ORDER BY 1 LIMIT 1000"); err != nil {
		return nil, err
	}
	rows, err := m.strs(ctx, engine, db, "SELECT name, COALESCE(default_version, ''), COALESCE(installed_version, ''), COALESCE(comment, '') FROM pg_available_extensions ORDER BY name")
	for _, r := range rows {
		c.Extensions = append(c.Extensions, Extension{r[0], r[1], r[2], r[3]})
	}
	return c, err
}

// Arg — параметр процедуры или функции.
type Arg struct {
	Name string `json:"name"`
	Mode string `json:"mode"` // IN, OUT, INOUT, VARIADIC
	Type string `json:"type"`
}

func (m *Manager) Args(ctx context.Context, engine, typ, id string, r Ref) ([]Arg, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	q, args := "SELECT COALESCE(PARAMETER_NAME, ''), COALESCE(PARAMETER_MODE, 'IN'), DTD_IDENTIFIER FROM information_schema.PARAMETERS WHERE SPECIFIC_SCHEMA = ? AND SPECIFIC_NAME = ? AND ROUTINE_TYPE = ? AND ORDINAL_POSITION > 0 ORDER BY ORDINAL_POSITION", []any{r.DB, r.Name, strings.ToUpper(typ)}
	if engine == Postgres {
		q, args = `SELECT COALESCE(p.proargnames[a.i], ''), CASE p.proargmodes[a.i] WHEN 'o' THEN 'OUT' WHEN 'b' THEN 'INOUT' WHEN 'v' THEN 'VARIADIC' ELSE 'IN' END, format_type(a.t, NULL)
FROM pg_proc p, unnest(COALESCE(p.proallargtypes, p.proargtypes::oid[])) WITH ORDINALITY a(t, i)
WHERE p.oid = $1::oid AND COALESCE(p.proargmodes[a.i], 'i') <> 't' ORDER BY a.i`, []any{id}
	}
	rows, err := m.strs(ctx, engine, r.DB, q, args...)
	out := []Arg{}
	for _, v := range rows {
		out = append(out, Arg{v[0], v[1], v[2]})
	}
	return out, err
}

// RenamePG переименовывает базу. force отключает от неё остальных.
func (m *Manager) RenamePG(ctx context.Context, db, to string, force bool) error {
	if err := checkNew("база", to); err != nil {
		return err
	}
	m.Release(Postgres, db)
	pool, err := m.pgPool("postgres")
	if err != nil {
		return err
	}
	if force {
		if _, err := pool.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", db); err != nil {
			return err
		}
	}
	_, err = pool.Exec(ctx, "ALTER DATABASE "+Quote(Postgres, db)+" RENAME TO "+Quote(Postgres, to))
	return err
}
