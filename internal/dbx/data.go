package dbx

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const (
	MaxRows  = 500
	cellMax  = 4096 // длиннее — только начало
	binHead  = 64
	binSniff = 512
	// CellLimit — предел значения, которое открывается целиком.
	CellLimit = 32 << 20
)

type Sort struct {
	Col  string `json:"col"`
	Desc bool   `json:"desc"`
}

type Query struct {
	Ref
	Filter Filter `json:"filter"`
	Sort   []Sort `json:"sort"`
	Limit  int    `json:"limit"`
	Offset int64  `json:"offset"`
	After  string `json:"after"`  // отметка последней строки: страница после неё
	Before string `json:"before"` // отметка первой строки: страница перед ней
	Last   bool   `json:"last"`
	mark   string // одна строка по её метке
}

// Page — страница строк. Ячейка: строка, null или Cell.
type Page struct {
	Columns []*Column `json:"columns"`
	Rows    [][]any   `json:"rows"`
	Keys    []string  `json:"keys"` // метка строки: по ней строка находится для правки и чтения целиком
	Sort    []Sort    `json:"sort"` // действующая сортировка
	More    bool      `json:"more"`
	First   string    `json:"first,omitempty"`
	End     string    `json:"end,omitempty"`
}

// Cell — двоичное или обрезанное значение.
type Cell struct {
	Text *string `json:"text,omitempty"`
	B64  *string `json:"b64,omitempty"`
	Size int64   `json:"size"`
	Mime string  `json:"mime,omitempty"`
}

var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// ImageType — тип картинки, которую можно показать; SVG сюда не входит.
func ImageType(head []byte) string {
	if t := http.DetectContentType(head); imageTypes[t] {
		return t
	}
	return ""
}

func encKey(v [][]byte) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decKey(s string, n int) ([][]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	var v [][]byte
	if err != nil || json.Unmarshal(b, &v) != nil || len(v) != n {
		return nil, errors.New("отметка строки устарела, обновите страницу")
	}
	return v, nil
}

// raw — значение столбца из прежнего ответа сервера.
func (b *builder) raw(c *Column, v []byte) error {
	if c.Kind == kBin {
		return b.val(c, hex.EncodeToString(v))
	}
	return b.val(c, string(v))
}

// expr — как столбец читается: текстом, начало длинного.
func (b *builder) expr(c *Column) (value string, long bool) {
	n := b.col(c, false)
	size := strconv.Itoa(cellMax)
	if c.Kind == kBin {
		size = strconv.Itoa(binSniff)
	}
	if b.engine == MySQL {
		switch {
		case c.Kind == kBit:
			return n + "+0", false
		case c.Kind == kGeo:
			return "LEFT(ST_AsText(" + n + "), " + size + ")", false
		case c.long:
			return "LEFT(" + n + ", " + size + ")", true
		}
		return n, false
	}
	switch {
	case c.Kind == kBin:
		return "substring(" + n + " FROM 1 FOR " + size + ")", true
	case c.long:
		return "left(" + n + "::text, " + size + ")", true
	}
	return n + "::text", false
}

func (b *builder) size(c *Column) string {
	n := b.col(c, false)
	if b.engine == MySQL {
		return "LENGTH(" + n + ")"
	}
	if c.Kind == kBin || c.Kind == kText && c.base == "text" {
		return "octet_length(" + n + ")"
	}
	return "octet_length(" + n + "::text)"
}

type sortCol struct {
	*Column
	desc bool
}

// order дополняет сортировку ключом: без этого строки с равными значениями прыгали бы между страницами.
func order(engine string, by map[string]*Column, key []string, in []Sort) (out []sortCol, keyset bool, err error) {
	seen := map[string]bool{}
	for _, s := range in {
		c := by[s.Col]
		if c == nil {
			return nil, false, fmt.Errorf("нет столбца %q", s.Col)
		}
		if engine == MySQL && c.Kind == kGeo {
			return nil, false, fmt.Errorf("по столбцу %s сортировать нельзя", c.Name)
		}
		if !seen[s.Col] {
			seen[s.Col] = true
			out = append(out, sortCol{c, s.Desc})
		}
	}
	desc := len(out) > 0 && out[len(out)-1].desc
	for _, k := range key {
		if !seen[k] {
			out = append(out, sortCol{by[k], desc})
		}
	}
	// Переход от строки к строке: значения сравнимы точно и без NULL.
	keyset = len(key) > 0
	for _, c := range out {
		if c.Null || c.Kind == kFloat || c.Kind == kBit || c.Kind == kEnum || c.Kind == kSet || c.noOrder(engine) {
			keyset = false
		}
	}
	return out, keyset, nil
}

// seek — условие «после строки v» в направлении обхода.
func (b *builder) seek(cols []sortCol, v [][]byte, reverse bool) error {
	op := func(c sortCol) string {
		if c.desc != reverse {
			return " < "
		}
		return " > "
	}
	same := true
	for _, c := range cols {
		same = same && c.desc == cols[0].desc
	}
	b.w("(")
	defer b.w(")")
	if b.engine == Postgres && same { // такую запись PostgreSQL ищет по индексу целиком
		b.w("(")
		for i, c := range cols {
			if i > 0 {
				b.w(", ")
			}
			b.w(b.col(c.Column, false))
		}
		b.w(")", op(cols[0]), "(")
		for i, c := range cols {
			if i > 0 {
				b.w(", ")
			}
			if err := b.raw(c.Column, v[i]); err != nil {
				return err
			}
		}
		b.w(")")
		return nil
	}
	if len(cols) > 1 { // граница по первому столбцу: по ней выбирается индекс
		b.w(b.col(cols[0].Column, false), strings.TrimRight(op(cols[0]), " "), "= ")
		if err := b.raw(cols[0].Column, v[0]); err != nil {
			return err
		}
		b.w(" AND (")
		defer b.w(")")
	}
	for i := range cols {
		if i > 0 {
			b.w(" OR ")
		}
		b.w("(")
		for j := 0; j <= i; j++ {
			o := " = "
			if j == i {
				o = op(cols[j])
			}
			if j > 0 {
				b.w(" AND ")
			}
			b.w(b.col(cols[j].Column, false), o)
			if err := b.raw(cols[j].Column, v[j]); err != nil {
				return err
			}
		}
		b.w(")")
	}
	return nil
}

type plan struct {
	b       *builder
	sort    []sortCol
	keyset  bool
	reverse bool
	lens    []bool // за столбцом следует его длина
	ident   []ident
}

// ident — часть метки строки: что прочитать и как потом найти.
type ident struct {
	col  *Column
	expr string
	find string // выражение и оператор сравнения; пусто: столбец ключа
	tail string
}

// idents: ключ; в PostgreSQL без ключа — место строки и отпечаток содержимого (место мог занять кто-то другой);
// в MySQL без ключа — значения всех столбцов, длинные отпечатком.
func (b *builder) idents(cols []*Column, key []string, ctid bool) (out []ident) {
	other := &Column{Kind: kOther}
	if len(key) > 0 {
		for _, c := range pick(cols, key) {
			x := b.col(c, false)
			if b.engine == Postgres && c.Kind != kBin {
				x += "::text"
			}
			out = append(out, ident{col: c, expr: x})
		}
		return out
	}
	if b.engine == Postgres {
		if ctid {
			out = []ident{{other, "t.ctid::text", "t.ctid = ", "::text::tid"}, {other, "md5(t::text)", "md5(t::text) = ", ""}}
		}
		return out
	}
	for _, c := range cols {
		x := b.col(c, false)
		switch {
		case c.Kind == kGeo:
			x = "MD5(ST_AsText(" + x + "))"
		case c.long:
			x = "MD5(" + x + ")"
		case c.Kind == kFloat:
			x = "CONCAT(" + x + ")"
		case c.Kind == kBit:
			x += "+0"
		case c.Kind == kText, c.Kind == kEnum, c.Kind == kSet:
			out = append(out, ident{other, x, "CONVERT(" + x + " USING utf8mb4) COLLATE utf8mb4_bin <=> ", ""})
			continue
		}
		out = append(out, ident{other, x, x + " <=> ", ""})
	}
	return out
}

// byMark — условие «именно эта строка».
func (b *builder) byMark(ids []ident, mark string) error {
	if len(ids) == 0 {
		return errors.New("строку этой таблицы нельзя найти однозначно")
	}
	v, err := decKey(mark, len(ids))
	if err != nil {
		return err
	}
	first := true
	for i, x := range ids {
		if x.find != "" && v[i] == nil && b.engine == Postgres {
			continue
		}
		if !first {
			b.w(" AND ")
		}
		first = false
		if x.find == "" {
			b.w(b.col(x.col, false), " = ")
			if err := b.raw(x.col, v[i]); err != nil {
				return err
			}
			continue
		}
		b.w(x.find)
		if v[i] == nil {
			b.w("NULL")
		} else {
			b.arg(string(v[i]))
		}
		b.w(x.tail)
	}
	return nil
}

// selectSQL строит выборку. Порядок в ответе: столбцы (с длинами), затем метка строки, затем столбцы сортировки.
func selectSQL(engine string, q Query, cols []*Column, key []string, ctid bool) (*plan, error) {
	by := colMap(cols)
	b := &builder{engine: engine, literal: q.Filter.raw(engine)}
	p := &plan{b: b, reverse: q.Before != "" || q.Last}
	var err error
	if p.sort, p.keyset, err = order(engine, by, key, q.Sort); err != nil {
		return nil, err
	}
	b.w("SELECT ")
	for i, c := range cols {
		if i > 0 {
			b.w(", ")
		}
		x, long := b.expr(c)
		b.w(x)
		if long {
			b.w(", ", b.size(c))
		}
		p.lens = append(p.lens, long)
	}
	full := func(c *Column) {
		b.w(", ", b.col(c, false))
		if engine == Postgres && c.Kind != kBin {
			b.w("::text")
		}
	}
	// При большом отступе PostgreSQL вычислял бы текст и для пропускаемых строк: сначала отбираем, потом читаем.
	deep := engine == Postgres && q.Offset >= 1000 && q.After == "" && !p.reverse
	p.ident = b.idents(cols, key, ctid)
	for _, x := range p.ident {
		if deep && strings.HasPrefix(x.expr, "md5(") {
			x.expr = "NULL" // t здесь — вложенный запрос, отпечаток был бы другим
		}
		b.w(", ", x.expr)
	}
	if p.keyset {
		for _, c := range p.sort {
			full(c.Column)
		}
	}
	b.w(" FROM ")
	if deep {
		b.w("(SELECT ")
		if ctid {
			b.w("t.ctid, ")
		}
		b.w("t.* FROM ")
	}
	b.w(q.Ref.sql(engine), " t")
	has, err := b.where(by, q.Filter)
	if err != nil {
		return nil, err
	}
	if q.mark != "" {
		b.w(" WHERE ")
		if err := b.byMark(p.ident, q.mark); err != nil {
			return nil, err
		}
	}
	if mark := q.After + q.Before; mark != "" {
		if !p.keyset {
			return nil, errors.New("при такой сортировке переход от строки к строке невозможен")
		}
		v, err := decKey(mark, len(p.sort))
		if err != nil {
			return nil, err
		}
		if has {
			b.w(" AND ")
		} else {
			b.w(" WHERE ")
		}
		if err := b.seek(p.sort, v, p.reverse); err != nil {
			return nil, err
		}
	}
	if q.Last && len(p.sort) == 0 {
		return nil, errors.New("последняя страница доступна только при сортировке")
	}
	for i, c := range p.sort {
		if i == 0 {
			b.w(" ORDER BY ")
		} else {
			b.w(", ")
		}
		b.w(b.col(c.Column, c.noOrder(engine)))
		if c.desc != p.reverse {
			b.w(" DESC")
		}
	}
	b.w(" LIMIT ", strconv.Itoa(q.Limit+1))
	if q.Offset > 0 && q.After == "" && !p.reverse {
		b.w(" OFFSET ", strconv.FormatInt(q.Offset, 10))
	}
	if deep {
		b.w(") t")
	}
	return p, nil
}

func unhex(v []byte) []byte {
	out, err := hex.DecodeString(strings.TrimPrefix(string(v), `\x`))
	if err != nil {
		return nil
	}
	return out
}

// bytesOf возвращает сами байты: PostgreSQL отдаёт bytea шестнадцатеричной записью.
func bytesOf(engine string, c *Column, v []byte) []byte {
	if v == nil {
		return nil
	}
	if engine == Postgres && c.Kind == kBin {
		return unhex(v)
	}
	return append([]byte{}, v...)
}

func cell(engine string, c *Column, v []byte, size int64) any {
	if v == nil {
		return nil
	}
	if c.Kind == kBin {
		b := bytesOf(engine, c, v)
		out := Cell{Size: size, Mime: ImageType(b)}
		if len(b) > binHead {
			b = b[:binHead]
		}
		s := base64.StdEncoding.EncodeToString(b)
		out.B64 = &s
		return out
	}
	s := string(v)
	if size > int64(len(v)) {
		return Cell{Text: &s, Size: size}
	}
	return s
}

func (m *Manager) hasCtid(ctx context.Context, engine string, r Ref, key []string) (bool, error) {
	if engine != Postgres || len(key) > 0 {
		return false, nil
	}
	rows, err := m.strs(ctx, engine, r.DB, "SELECT 1 "+pgFind+" WHERE c.relkind IN ('r','m')", r.Schema, r.Name)
	return len(rows) > 0, err
}

// Rows читает страницу таблицы.
func (m *Manager) Rows(ctx context.Context, engine string, q Query) (*Page, error) {
	if q.Limit < 1 || q.Limit > MaxRows {
		return nil, fmt.Errorf("строк на странице: от 1 до %d", MaxRows)
	}
	if q.Offset < 0 {
		return nil, errors.New("некорректный номер строки")
	}
	cols, key, err := m.base(ctx, engine, q.Ref)
	if err != nil {
		return nil, err
	}
	ctid, err := m.hasCtid(ctx, engine, q.Ref, key)
	if err != nil {
		return nil, err
	}
	p, err := selectSQL(engine, q, cols, key, ctid)
	if err != nil {
		return nil, err
	}
	pg := &Page{Columns: cols, Rows: [][]any{}, Keys: []string{}, Sort: []Sort{}}
	for _, s := range p.sort {
		pg.Sort = append(pg.Sort, Sort{s.Name, s.desc})
	}
	var marks []string
	n := 0
	err = m.query(ctx, engine, q.DB, p.b.sb.String(), p.b.args, func(v [][]byte) error {
		if n++; n > q.Limit {
			pg.More = true
			return nil
		}
		row, i := make([]any, len(cols)), 0
		for j, c := range cols {
			size := int64(len(v[i]))
			if p.lens[j] {
				size = atoi(string(v[i+1]))
			}
			row[j] = cell(engine, c, v[i], size)
			i++
			if p.lens[j] {
				i++
			}
		}
		pg.Rows = append(pg.Rows, row)
		take := func(cs []*Column) string {
			var k [][]byte
			for _, c := range cs {
				k = append(k, bytesOf(engine, c, v[i]))
				i++
			}
			return encKey(k)
		}
		if len(p.ident) > 0 {
			ks := make([]*Column, len(p.ident))
			for j, x := range p.ident {
				ks[j] = x.col
			}
			pg.Keys = append(pg.Keys, take(ks))
		}
		if p.keyset {
			var cs []*Column
			for _, s := range p.sort {
				cs = append(cs, s.Column)
			}
			marks = append(marks, take(cs))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if p.reverse {
		flip(pg.Rows)
		flip(pg.Keys)
		flip(marks)
	}
	if len(marks) > 0 {
		pg.First, pg.End = marks[0], marks[len(marks)-1]
	}
	return pg, nil
}

func flip[T any](s []T) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

func pick(cols []*Column, names []string) []*Column {
	by := colMap(cols)
	out := make([]*Column, len(names))
	for i, n := range names {
		out[i] = by[n]
	}
	return out
}

// Count считает строки точно; срок задаёт ctx.
func (m *Manager) Count(ctx context.Context, engine string, r Ref, f Filter) (int64, error) {
	cols, _, err := m.base(ctx, engine, r)
	if err != nil {
		return 0, err
	}
	b := &builder{engine: engine, literal: f.raw(engine)}
	b.w("SELECT COUNT(*) FROM ", r.sql(engine), " t")
	if _, err := b.where(colMap(cols), f); err != nil {
		return 0, err
	}
	rows, err := m.strs(ctx, engine, r.DB, b.sb.String(), b.args...)
	if err != nil {
		return 0, err
	}
	return atoi(rows[0][0]), nil
}

// ErrTooBig — значение больше CellLimit.
var ErrTooBig = fmt.Errorf("значение больше %d МБ и целиком не открывается", CellLimit>>20)

// Value возвращает значение ячейки целиком. binary: это байты, а не текст.
func (m *Manager) Value(ctx context.Context, engine string, r Ref, column, mark string) (v []byte, binary bool, err error) {
	cols, key, err := m.base(ctx, engine, r)
	if err != nil {
		return nil, false, err
	}
	c := colMap(cols)[column]
	if c == nil {
		return nil, false, fmt.Errorf("нет столбца %q", column)
	}
	b := &builder{engine: engine}
	x := b.col(c, false)
	switch {
	case engine == MySQL && c.Kind == kGeo:
		x = "ST_AsText(" + x + ")"
	case engine == MySQL && c.Kind == kBit:
		x += "+0"
	case engine == Postgres && c.Kind != kBin:
		x += "::text"
	}
	lim := strconv.Itoa(CellLimit)
	b.w("SELECT CASE WHEN ", b.size(c), " <= ", lim, " THEN ", x, " END, ", b.size(c), " FROM ", r.sql(engine), " t WHERE ")
	ctid, err := m.hasCtid(ctx, engine, r, key)
	if err != nil {
		return nil, false, err
	}
	if err := b.byMark(b.idents(cols, key, ctid), mark); err != nil {
		return nil, false, err
	}
	b.w(" LIMIT 1")
	found, big := false, false
	err = m.query(ctx, engine, r.DB, b.sb.String(), b.args, func(row [][]byte) error {
		found = true
		big = row[0] == nil && atoi(string(row[1])) > CellLimit
		if row[0] != nil {
			v = bytesOf(engine, c, row[0])
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, false, err
	case !found:
		return nil, false, errors.New("строки уже нет")
	case big:
		return nil, false, ErrTooBig
	}
	return v, c.Kind == kBin, nil
}

var labelNames = []string{"name", "title", "label", "full_name", "fullname", "display_name", "username", "user_name", "login", "user_login", "post_title", "email", "caption", "subject", "slug", "code"}

// labelCol выбирает столбец, по которому строку узнаёт человек.
func labelCol(cols []*Column, not string) *Column {
	low := map[string]*Column{}
	var first *Column
	for _, c := range cols {
		if c.Name == not || c.Kind != kText {
			continue
		}
		low[strings.ToLower(c.Name)] = c
		if first == nil {
			first = c
		}
	}
	for _, n := range labelNames {
		if c := low[n]; c != nil {
			return c
		}
	}
	return first
}

// Labels находит подписи строк, на которые ссылается внешний ключ.
func (m *Manager) Labels(ctx context.Context, engine string, r Ref, col string, values []string) (map[string]string, error) {
	out := map[string]string{}
	if len(values) == 0 {
		return out, nil
	}
	if len(values) > MaxRows {
		return nil, errors.New("слишком много значений")
	}
	cols, _, err := m.base(ctx, engine, r)
	if err != nil {
		return nil, err
	}
	by := colMap(cols)
	lc := labelCol(cols, col)
	if by[col] == nil || lc == nil || by[col].Kind == kBin {
		return out, nil
	}
	b := &builder{engine: engine}
	b.w("SELECT ", b.col(by[col], false))
	if engine == Postgres {
		b.w("::text")
	}
	b.w(", LEFT(", b.col(lc, true), ", 60) FROM ", r.sql(engine), " t")
	if _, err := b.where(by, Filter{Conds: []Cond{{Col: col, Op: "in", In: values}}}); err != nil {
		return nil, err
	}
	rows, err := m.strs(ctx, engine, r.DB, b.sb.String(), b.args...)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		out[v[0]] = v[1]
	}
	return out, nil
}
