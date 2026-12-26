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
	Extra     string   `json:"extra,omitempty"`
	Collation string   `json:"collation,omitempty"`
	Comment   string   `json:"comment,omitempty"`
	Values    []string `json:"values,omitempty"` // ENUM и SET
	base      string
	long      bool // значение может быть длинным, читаем начало
}

type IndexCol struct {
	Name string `json:"name"` // столбец или выражение
	Expr bool   `json:"expr,omitempty"`
	Desc bool   `json:"desc,omitempty"`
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
