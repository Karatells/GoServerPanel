package dbx

import (
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Ref — таблица, представление или другой объект. Схема есть только в PostgreSQL.
type Ref struct {
	DB     string `json:"db"`
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name"`
}

// Quote экранирует имя объекта: параметром запроса имя передать нельзя.
func Quote(engine, name string) string {
	q := "`"
	if engine == Postgres {
		q = `"`
	}
	return q + strings.ReplaceAll(name, q, q+q) + q
}

func (r Ref) sql(engine string) string {
	if engine == Postgres {
		return Quote(engine, r.Schema) + "." + Quote(engine, r.Name)
	}
	return Quote(engine, r.DB) + "." + Quote(engine, r.Name)
}

func (r Ref) check(engine string) error {
	if r.DB == "" || r.Name == "" || (engine == Postgres && r.Schema == "") {
		return errors.New("не указана таблица")
	}
	if strings.ContainsRune(r.DB+r.Schema+r.Name, 0) {
		return errors.New("недопустимое имя")
	}
	return nil
}

// Виды значений: от них зависят условия фильтра, выравнивание и поле ввода.
const (
	kInt   = "int"
	kDec   = "dec"
	kFloat = "float"
	kBool  = "bool"
	kText  = "text"
	kDate  = "date"
	kEnum  = "enum"
	kSet   = "set"
	kJSON  = "json"
	kBin   = "bin"
	kBit   = "bit"
	kGeo   = "geo"
	kOther = "other"
)

// builder собирает запрос и параметры в порядке их появления.
type builder struct {
	engine  string
	sb      strings.Builder
	args    []any
	literal bool // значения прямо в тексте: только для показа человеку
	bare    bool // без псевдонима t: MariaDB не понимает его в DELETE
}

func (b *builder) w(s ...string) {
	for _, x := range s {
		b.sb.WriteString(x)
	}
}

// Literal — значение в записи SQL.
func Literal(engine string, v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		if engine == MySQL {
			return "x'" + hex.EncodeToString(x) + "'"
		}
		return `'\x` + hex.EncodeToString(x) + "'"
	}
	s := strings.ReplaceAll(fmt.Sprint(v), "'", "''")
	if engine == MySQL {
		s = strings.ReplaceAll(s, `\`, `\\`)
	}
	return "'" + s + "'"
}

func (b *builder) arg(v any) {
	if b.literal {
		b.w(Literal(b.engine, v))
		return
	}
	b.args = append(b.args, v)
	if b.engine == Postgres {
		b.w("$", strconv.Itoa(len(b.args)))
	} else {
		b.w("?")
	}
}

var numRe = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d{1,3})?$`)

// val добавляет значение, приведённое к виду столбца.
func (b *builder) val(c *Column, v string) error {
	if strings.ContainsRune(v, 0) && b.engine == Postgres {
		return errors.New("значение содержит нулевой байт")
	}
	switch c.Kind {
	case kInt, kDec, kFloat, kBit:
		if b.engine == Postgres {
			break // тип параметра PostgreSQL выводит из столбца
		}
		// Строку MySQL сравнивает с числом через double и теряет точность, поэтому нужна числовая запись.
		v = strings.TrimSpace(v)
		if !numRe.MatchString(v) {
			return fmt.Errorf("столбец %s: %q не число", c.Name, v)
		}
		b.w(v)
		return nil
	case kBin:
		raw, err := hex.DecodeString(strings.TrimPrefix(strings.ReplaceAll(v, " ", ""), "0x"))
		if err != nil {
			return fmt.Errorf("столбец %s: двоичное значение пишется шестнадцатеричными цифрами", c.Name)
		}
		if b.engine == MySQL {
			b.w("x'", hex.EncodeToString(raw), "'")
		} else {
			b.arg(raw)
			b.w("::bytea")
		}
		return nil
	}
	b.arg(v)
	return nil
}

// col — столбец в выражении. asText: сравнивать и сортировать как текст.
func (b *builder) col(c *Column, asText bool) string {
	n := "t." + Quote(b.engine, c.Name)
	if b.bare {
		n = n[2:]
	}
	if !asText {
		return n
	}
	if b.engine == Postgres {
		return n + "::text"
	}
	if c.Kind == kText || c.Kind == kEnum || c.Kind == kSet {
		return n
	}
	return "CAST(" + n + " AS CHAR)"
}

// noOrder: у типа нет сравнения, работаем с текстом.
func (c *Column) noOrder(engine string) bool {
	if engine == Postgres {
		return c.base == "json" || c.base == "xml" || c.Kind == kGeo
	}
	return c.Kind == kJSON || c.Kind == kGeo
}

// Cond — одно условие фильтра.
type Cond struct {
	Col string   `json:"col"`
	Op  string   `json:"op"`
	Val string   `json:"val"`
	To  string   `json:"to"`
	In  []string `json:"in"`
}

// Filter — условия, соединённые через И (или через ИЛИ, если Any).
type Filter struct {
	Any   bool   `json:"any"`
	Conds []Cond `json:"conds"`
	SQL   string `json:"sql,omitempty"` // своё условие; кто может его передать, решает обработчик
}

// raw: в своём условии есть «?», который драйвер MySQL принял бы за параметр, поэтому значения пишутся прямо в текст.
func (f Filter) raw(engine string) bool { return engine == MySQL && strings.Contains(f.SQL, "?") }

var likeEsc = strings.NewReplacer("|", "||", "%", "|%", "_", "|_")

func (b *builder) cond(cols map[string]*Column, c Cond) error {
	col := cols[c.Col]
	if col == nil {
		return fmt.Errorf("нет столбца %q", c.Col)
	}
	pg := b.engine == Postgres
	plain := b.col(col, col.noOrder(b.engine))
	if !pg && col.Kind == kFloat && (c.Op == "eq" || c.Op == "ne") {
		// FLOAT хранится неточно: 0.1 в столбце не равно числу 0.1
		plain, col = "CONCAT("+plain+")", &Column{Name: col.Name, Kind: kText}
	}
	like := func(not, pre, post string) {
		op := " LIKE "
		if pg {
			op = " ILIKE "
		}
		b.w(b.col(col, true), not, op)
		b.arg(pre + likeEsc.Replace(c.Val) + post)
		b.w(" ESCAPE '|'")
	}
	if col.Kind == kBin {
		switch c.Op {
		case "contains", "ncontains", "starts", "ends", "re":
			return fmt.Errorf("столбец %s двоичный: поиск по тексту недоступен", col.Name)
		}
	}
	cmp := map[string]string{"lt": " < ", "le": " <= ", "gt": " > ", "ge": " >= "}
	switch c.Op {
	case "eq":
		b.w(plain, " = ")
		return b.val(col, c.Val)
	case "ne": // строки с NULL остаются: «кроме new» не должно прятать пустые
		if pg {
			b.w(plain, " IS DISTINCT FROM ")
			return b.val(col, c.Val)
		}
		b.w("NOT (", plain, " <=> ")
		if err := b.val(col, c.Val); err != nil {
			return err
		}
		b.w(")")
	case "lt", "le", "gt", "ge":
		b.w(plain, cmp[c.Op])
		return b.val(col, c.Val)
	case "between":
		b.w(plain, " BETWEEN ")
		if err := b.val(col, c.Val); err != nil {
			return err
		}
		b.w(" AND ")
		return b.val(col, c.To)
	case "in":
		if len(c.In) == 0 || len(c.In) > 1000 {
			return errors.New("список значений: от 1 до 1000")
		}
		b.w(plain, " IN (")
		for i, v := range c.In {
			if i > 0 {
				b.w(", ")
			}
			if err := b.val(col, v); err != nil {
				return err
			}
		}
		b.w(")")
	case "contains":
		like("", "%", "%")
	case "ncontains":
		b.w("(", b.col(col, false), " IS NULL OR ")
		like(" NOT", "%", "%")
		b.w(")")
	case "starts":
		like("", "", "%")
	case "ends":
		like("", "%", "")
	case "re":
		op := " REGEXP "
		if pg {
			op = " ~* "
		}
		b.w(b.col(col, true), op)
		b.arg(c.Val)
	case "null":
		b.w(b.col(col, false), " IS NULL")
	case "nnull":
		b.w(b.col(col, false), " IS NOT NULL")
	case "empty":
		b.w(b.col(col, true), " = ''")
	case "nempty":
		b.w(b.col(col, true), " <> ''")
	default:
		return fmt.Errorf("неизвестное условие %q", c.Op)
	}
	return nil
}

func (b *builder) where(cols map[string]*Column, f Filter) (bool, error) {
	if len(f.Conds) == 0 && f.SQL == "" {
		return false, nil
	}
	if len(f.Conds) > 50 {
		return false, errors.New("слишком много условий")
	}
	sep := " AND "
	if f.Any {
		sep = " OR "
	}
	b.w(" WHERE ")
	if f.SQL != "" {
		if err := checkExpr(b.engine, f.SQL); err != nil {
			return false, err
		}
		b.w("(", f.SQL, "\n)") // перевод строки: в конце может стоять комментарий
		if len(f.Conds) == 0 {
			return true, nil
		}
		b.w(" AND ")
	}
	b.w("(")
	for i, c := range f.Conds {
		if i > 0 {
			b.w(sep)
		}
		if err := b.cond(cols, c); err != nil {
			return false, err
		}
	}
	b.w(")")
	return true, nil
}
