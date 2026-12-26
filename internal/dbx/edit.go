package dbx

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Val — новое значение ячейки: текст, NULL (всё пусто), байты или функция.
type Val struct {
	V   *string `json:"v"`
	B64 *string `json:"b64,omitempty"`
	Fn  string  `json:"fn,omitempty"`
}

// Change — правка одной строки. Old — прежние значения изменяемых столбцов: так видно, что строку никто не успел изменить.
type Change struct {
	Op  string         `json:"op"` // update, insert, delete
	Key string         `json:"key"`
	Set map[string]Val `json:"set"`
	Old map[string]Val `json:"old"`
}

const maxChanges = 5000

// ChangeError указывает на правку, из-за которой откатилось всё.
type ChangeError struct {
	Index    int
	Conflict bool // строку изменил или удалил кто-то другой
	Err      error
}

func (e *ChangeError) Error() string { return e.Err.Error() }
func (e *ChangeError) Unwrap() error { return e.Err }

func fnSQL(engine, fn string) string {
	pg := engine == Postgres
	switch fn {
	case "default":
		return "DEFAULT"
	case "now":
		return "NOW()"
	case "today":
		return "CURRENT_DATE"
	case "uuid":
		if pg {
			return "gen_random_uuid()"
		}
		return "UUID()"
	}
	return ""
}

// value записывает новое значение столбца.
func (b *builder) value(c *Column, v Val) error {
	switch v.Fn {
	case "":
	case "md5", "sha256":
		if v.V == nil {
			return fmt.Errorf("столбец %s: нет значения для хеша", c.Name)
		}
		switch {
		case v.Fn == "md5":
			b.w("MD5(")
			b.arg(*v.V)
			b.w(")")
		case b.engine == MySQL:
			b.w("SHA2(")
			b.arg(*v.V)
			b.w(", 256)")
		default:
			b.w("encode(sha256(convert_to(")
			b.arg(*v.V)
			b.w(", 'UTF8')), 'hex')")
		}
		return nil
	default:
		s := fnSQL(b.engine, v.Fn)
		if s == "" {
			return fmt.Errorf("неизвестная функция %q", v.Fn)
		}
		b.w(s)
		return nil
	}
	if v.B64 != nil {
		raw, err := base64.StdEncoding.DecodeString(*v.B64)
		if err != nil {
			return fmt.Errorf("столбец %s: испорченные данные", c.Name)
		}
		if c.Kind == kBin {
			b.arg(raw)
			if b.engine == Postgres {
				b.w("::bytea")
			}
		} else {
			b.arg(string(raw))
		}
		return nil
	}
	if v.V == nil {
		b.w("NULL")
		return nil
	}
	if c.Kind == kGeo && b.engine == MySQL {
		b.w("ST_GeomFromText(")
		b.arg(*v.V)
		b.w(")")
		return nil
	}
	return b.val(c, *v.V)
}

// same — условие «в столбце всё ещё прежнее значение». Сравнение побуквенное: регистр тоже чужая правка.
func (b *builder) same(c *Column, v Val) error {
	x := b.col(c, false)
	if v.V == nil && v.B64 == nil {
		b.w(x, " IS NULL")
		return nil
	}
	if c.Kind == kBin {
		if v.B64 == nil {
			return fmt.Errorf("столбец %s: нет прежнего значения", c.Name)
		}
		b.w(x, " = ")
		return b.value(c, v)
	}
	if v.V == nil {
		return fmt.Errorf("столбец %s: нет прежнего значения", c.Name)
	}
	if b.engine == Postgres {
		b.w(x, "::text = ")
		b.arg(*v.V)
		return nil
	}
	switch c.Kind {
	case kText, kEnum, kSet, kJSON:
		b.w("CONVERT(", x, " USING utf8mb4) COLLATE utf8mb4_bin = ")
	case kGeo:
		b.w("ST_AsText(", x, ") = ")
	default:
		b.w(x, " = ")
		return b.val(c, *v.V)
	}
	b.arg(*v.V)
	return nil
}

type target struct {
	engine string
	ref    Ref
	cols   []*Column
	key    []string
	ctid   bool
}

func (m *Manager) target(ctx context.Context, engine string, r Ref) (*target, error) {
	cols, key, err := m.base(ctx, engine, r)
	if err != nil {
		return nil, err
	}
	ctid, err := m.hasCtid(ctx, engine, r, key)
	return &target{engine, r, cols, key, ctid}, err
}

func (t *target) builder(literal bool) *builder {
	return &builder{engine: t.engine, literal: literal, bare: t.engine == MySQL}
}

// from — таблица в UPDATE и DELETE. PostgreSQL нужен псевдоним для отпечатка строки.
func (t *target) from() string {
	if t.engine == Postgres {
		return t.ref.sql(t.engine) + " t"
	}
	return t.ref.sql(t.engine)
}

func (t *target) changeSQL(b *builder, c Change) error {
	by := colMap(t.cols)
	for n := range c.Set {
		if by[n] == nil {
			return fmt.Errorf("нет столбца %q", n)
		}
		if by[n].Generated != "" {
			return fmt.Errorf("столбец %s вычисляется, записать в него нельзя", n)
		}
	}
	var set []*Column // в порядке таблицы: SQL получается одинаковым
	for _, x := range t.cols {
		if _, ok := c.Set[x.Name]; ok {
			set = append(set, x)
		}
	}
	switch c.Op {
	case "insert":
		b.w("INSERT INTO ", t.ref.sql(t.engine))
		if len(set) == 0 {
			if t.engine == Postgres {
				b.w(" DEFAULT VALUES")
			} else {
				b.w(" () VALUES ()")
			}
			return nil
		}
		b.w(" (")
		for i, x := range set {
			if i > 0 {
				b.w(", ")
			}
			b.w(Quote(t.engine, x.Name))
		}
		b.w(") VALUES (")
		for i, x := range set {
			if i > 0 {
				b.w(", ")
			}
			if err := b.value(x, c.Set[x.Name]); err != nil {
				return err
			}
		}
		b.w(")")
		return nil
	case "update":
		if len(set) == 0 {
			return errors.New("в правке нет изменений")
		}
		b.w("UPDATE ", t.from(), " SET ")
		for i, x := range set {
			if i > 0 {
				b.w(", ")
			}
			b.w(Quote(t.engine, x.Name), " = ")
			if err := b.value(x, c.Set[x.Name]); err != nil {
				return err
			}
		}
	case "delete":
		b.w("DELETE FROM ", t.from())
	default:
		return fmt.Errorf("неизвестная правка %q", c.Op)
	}
	b.w(" WHERE ")
	if err := b.byMark(b.idents(t.cols, t.key, t.ctid), c.Key); err != nil {
		return err
	}
	for _, x := range t.cols {
		// дробные числа с плавающей точкой неточны: сравнение ложно сообщало бы о чужой правке
		if old, ok := c.Old[x.Name]; ok && x.Kind != kFloat {
			b.w(" AND ")
			if err := b.same(x, old); err != nil {
				return err
			}
		}
	}
	if t.engine == MySQL && len(t.key) == 0 {
		b.w(" LIMIT 1")
	}
	return nil
}

// PlanChanges показывает SQL правок, ничего не выполняя.
func (m *Manager) PlanChanges(ctx context.Context, engine string, r Ref, cs []Change) ([]string, error) {
	t, err := m.checkChanges(ctx, engine, r, cs)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(cs))
	for i, c := range cs {
		b := t.builder(true)
		if err := t.changeSQL(b, c); err != nil {
			return nil, &ChangeError{Index: i, Err: err}
		}
		out[i] = b.sb.String()
	}
	return out, nil
}

func (m *Manager) checkChanges(ctx context.Context, engine string, r Ref, cs []Change) (*target, error) {
	if len(cs) == 0 || len(cs) > maxChanges {
		return nil, fmt.Errorf("правок за один раз: от 1 до %d", maxChanges)
	}
	return m.target(ctx, engine, r)
}

// ApplyChanges выполняет правки одной транзакцией. Каждая обязана затронуть ровно одну строку.
func (m *Manager) ApplyChanges(ctx context.Context, engine string, r Ref, cs []Change) error {
	t, err := m.checkChanges(ctx, engine, r, cs)
	if err != nil {
		return err
	}
	last := 0
	err = m.write(ctx, engine, r.DB, func(exec execFn) error {
		for i, c := range cs {
			last = i
			b := t.builder(false)
			if err := t.changeSQL(b, c); err != nil {
				return &ChangeError{Index: i, Err: err}
			}
			n, err := exec(b.sb.String(), b.args)
			if err != nil {
				return &ChangeError{Index: i, Err: err}
			}
			if n == 0 && c.Op != "insert" {
				return &ChangeError{Index: i, Conflict: true, Err: errors.New("строку успел изменить или удалить кто-то другой")}
			}
			if n != 1 {
				return &ChangeError{Index: i, Err: fmt.Errorf("правка затронула бы %d строк вместо одной", n)}
			}
		}
		return nil
	})
	var ce *ChangeError
	if err != nil && !errors.As(err, &ce) && len(cs) == 1 {
		return &ChangeError{Index: last, Err: err}
	}
	return err
}

// Row читает одну строку по метке; nil — строки уже нет.
func (m *Manager) Row(ctx context.Context, engine string, r Ref, mark string) (*Page, error) {
	if mark == "" {
		return nil, errors.New("нет метки строки")
	}
	p, err := m.Rows(ctx, engine, Query{Ref: r, Limit: 1, mark: mark})
	if err != nil || len(p.Rows) == 0 {
		return nil, err
	}
	return p, nil
}

// Mass — действие для всех строк, подходящих под условия.
type Mass struct {
	Action  string `json:"action"` // set, replace, delete
	Filter  Filter `json:"filter"`
	Col     string `json:"col"`
	Val     Val    `json:"val"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

func (t *target) massSQL(b *builder, a Mass, count bool) error {
	by := colMap(t.cols)
	c := by[a.Col]
	if a.Action != "delete" {
		if c == nil {
			return fmt.Errorf("нет столбца %q", a.Col)
		}
		if c.Generated != "" {
			return fmt.Errorf("столбец %s вычисляется, записать в него нельзя", c.Name)
		}
	}
	switch {
	case a.Action != "delete" && a.Action != "set" && a.Action != "replace":
		return fmt.Errorf("неизвестное действие %q", a.Action)
	case a.Action == "replace" && c.Kind != kText:
		return errors.New("заменить можно только в текстовом столбце")
	case a.Action == "replace" && a.Find == "":
		return errors.New("не указано, что заменить")
	}
	switch {
	case count:
		b.w("SELECT COUNT(*) FROM ", t.from())
	case a.Action == "delete":
		b.w("DELETE FROM ", t.from())
	case a.Action == "set":
		b.w("UPDATE ", t.from(), " SET ", Quote(t.engine, c.Name), " = ")
		if err := b.value(c, a.Val); err != nil {
			return err
		}
	default:
		b.w("UPDATE ", t.from(), " SET ", Quote(t.engine, c.Name), " = REPLACE(", b.col(c, true), ", ")
		b.arg(a.Find)
		b.w(", ")
		b.arg(a.Replace)
		b.w(")")
	}
	has, err := b.where(by, a.Filter)
	if err != nil {
		return err
	}
	if a.Action == "replace" {
		b.w(map[bool]string{true: " AND ", false: " WHERE "}[has])
		if t.engine == Postgres {
			b.w("strpos(", b.col(c, true), ", ")
		} else {
			b.w("INSTR(CONVERT(", b.col(c, false), " USING utf8mb4) COLLATE utf8mb4_bin, ")
		}
		b.arg(a.Find)
		b.w(") > 0")
	}
	return nil
}

// PlanMass показывает SQL и точное число строк.
func (m *Manager) PlanMass(ctx context.Context, engine string, r Ref, a Mass) (string, int64, error) {
	t, err := m.target(ctx, engine, r)
	if err != nil {
		return "", 0, err
	}
	show, count := t.builder(true), t.builder(a.Filter.raw(engine))
	if err := t.massSQL(show, a, false); err != nil {
		return "", 0, err
	}
	if err := t.massSQL(count, a, true); err != nil {
		return "", 0, err
	}
	rows, err := m.strs(ctx, engine, r.DB, count.sb.String(), count.args...)
	if err != nil {
		return "", 0, err
	}
	return strings.TrimSpace(show.sb.String()), atoi(rows[0][0]), nil
}

// ErrCount — за время подтверждения число подходящих строк изменилось.
var ErrCount = errors.New("число подходящих строк изменилось, ничего не выполнено: посмотрите план ещё раз")

// ApplyMass выполняет действие, если оно затронет ровно want строк.
func (m *Manager) ApplyMass(ctx context.Context, engine string, r Ref, a Mass, want int64) error {
	t, err := m.target(ctx, engine, r)
	if err != nil {
		return err
	}
	b := t.builder(a.Filter.raw(engine))
	if err := t.massSQL(b, a, false); err != nil {
		return err
	}
	return m.write(ctx, engine, r.DB, func(exec execFn) error {
		n, err := exec(b.sb.String(), b.args)
		if err == nil && n != want {
			err = ErrCount
		}
		return err
	})
}

// Lookup подсказывает значения для внешнего ключа: по подписи или началу самого значения.
func (m *Manager) Lookup(ctx context.Context, engine string, r Ref, col, q string) ([][2]string, error) {
	cols, _, err := m.base(ctx, engine, r)
	if err != nil {
		return nil, err
	}
	by := colMap(cols)
	c := by[col]
	if c == nil || c.Kind == kBin {
		return [][2]string{}, nil
	}
	lc := labelCol(cols, col)
	b := &builder{engine: engine}
	b.w("SELECT ", b.col(c, false))
	if engine == Postgres {
		b.w("::text")
	}
	f := Filter{Any: true}
	if lc != nil {
		b.w(", LEFT(", b.col(lc, true), ", 60)")
		f.Conds = append(f.Conds, Cond{Col: lc.Name, Op: "contains", Val: q})
	} else {
		b.w(", ''")
	}
	f.Conds = append(f.Conds, Cond{Col: col, Op: "starts", Val: q})
	b.w(" FROM ", r.sql(engine), " t")
	if q != "" {
		if _, err := b.where(by, f); err != nil {
			return nil, err
		}
	}
	b.w(" LIMIT 30")
	rows, err := m.strs(ctx, engine, r.DB, b.sb.String(), b.args...)
	out := make([][2]string, 0, len(rows))
	for _, v := range rows {
		out = append(out, [2]string{v[0], v[1]})
	}
	return out, err
}
