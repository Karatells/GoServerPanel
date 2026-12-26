package dbx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Загрузка строк из CSV, TSV, JSON и JSON Lines.

type ImportRows struct {
	Ref
	Format   string    `json:"format"` // csv, tsv, json, jsonl
	Delim    string    `json:"delim"`
	Charset  string    `json:"charset"` // utf8, cp1251; пусто — определить
	NoHead   bool      `json:"no_head"`
	Map      []string  `json:"map"`      // столбец таблицы для каждого столбца файла; пусто — не загружать
	Conflict string    `json:"conflict"` // stop, skip, update
	Clear    bool      `json:"clear"`    // сначала удалить все строки
	Create   []*Column `json:"create"`   // создать таблицу
	Primary  []string  `json:"primary"`
}

type field struct {
	s      string
	null   bool
	quoted bool
}

type rowReader interface {
	names() []string
	next() ([]field, error) // io.EOF — конец
	at() int                // номер строки файла, для JSON — номер записи
}

// Preview — начало файла и догадки о нём.
type Preview struct {
	Format  string      `json:"format"`
	Delim   string      `json:"delim"`
	Charset string      `json:"charset"`
	NoHead  bool        `json:"no_head"`
	Names   []string    `json:"names"`
	Rows    [][]*string `json:"rows"`
	Columns []*Column   `json:"columns"` // типы для новой таблицы
}

const sniff = 256 << 10

func (o *ImportRows) open(r io.Reader) (rowReader, error) {
	br := bufio.NewReaderSize(r, sniff)
	head, err := br.Peek(sniff)
	if err != nil && err != io.EOF && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, err
	}
	if len(bytes.TrimSpace(head)) == 0 {
		return nil, errors.New("файл пуст")
	}
	if bytes.HasPrefix(head, []byte("\xff\xfe")) || bytes.HasPrefix(head, []byte("\xfe\xff")) {
		return nil, errors.New("файл в UTF-16: сохраните его в UTF-8")
	}
	bom := bytes.HasPrefix(head, []byte("\ufeff"))
	if bom {
		_, _ = br.Discard(3)
		head = head[3:]
	}
	if o.Charset == "" {
		o.Charset = "utf8"
		probe := head
		for i := 0; i < 3 && len(probe) > 0 && len(head) >= sniff-3 && !utf8.Valid(probe); i++ {
			probe = probe[:len(probe)-1] // знак на краю мог не поместиться
		}
		if !bom && !utf8.Valid(probe) {
			o.Charset = "cp1251"
		}
	}
	if o.Format == "" {
		switch t := bytes.TrimSpace(head); {
		case t[0] == '[':
			o.Format = "json"
		case t[0] == '{':
			o.Format = "jsonl"
		default:
			o.Format = "csv"
		}
	}
	switch o.Format {
	case "tsv":
		o.Delim = "\t"
	case "csv":
		if o.Delim == "" {
			o.Delim = guessDelim(head)
		}
		if len(o.Delim) != 1 {
			return nil, errors.New("разделитель — один знак")
		}
	case "json", "jsonl":
		return newJSONReader(br, o.Format == "json")
	default:
		return nil, fmt.Errorf("неизвестный формат %q", o.Format)
	}
	c := &csvReader{r: br, delim: o.Delim[0], line: 1, cp: o.Charset == "cp1251"}
	first, err := c.next()
	if err != nil {
		return nil, err
	}
	if o.NoHead {
		c.back = first
		for i := range first {
			c.cols = append(c.cols, "столбец "+strconv.Itoa(i+1))
		}
		return c, nil
	}
	used := map[string]bool{}
	for i, f := range first {
		n := strings.TrimSpace(f.s)
		if n == "" {
			n = "столбец " + strconv.Itoa(i+1)
		}
		for base, k := n, 2; used[strings.ToLower(n)]; k++ {
			n = base + "_" + strconv.Itoa(k)
		}
		used[strings.ToLower(n)] = true
		c.cols = append(c.cols, n)
	}
	return c, nil
}

// guessDelim выбирает знак, которого в первых строках поровну и больше всего.
func guessDelim(head []byte) string {
	best, score := ",", 0
	for _, d := range []byte(",;\t|") {
		c := &csvReader{r: bufio.NewReader(bytes.NewReader(head)), delim: d, line: 1, cp: true}
		n, same := 0, 0
		for i := 0; i < 10; i++ {
			f, err := c.next()
			if err != nil {
				break
			}
			if i == 0 {
				n = len(f)
			}
			if len(f) == n {
				same++
			}
		}
		if s := (n - 1) * same; s > score {
			best, score = string(d), s
		}
	}
	return best
}

const maxField = 64 << 20

type csvReader struct {
	r     *bufio.Reader
	delim byte
	line  int
	start int
	cp    bool
	cols  []string
	back  []field
}

func (c *csvReader) names() []string { return c.cols }
func (c *csvReader) at() int         { return c.start }

func (c *csvReader) next() ([]field, error) {
	if c.back != nil {
		f := c.back
		c.back = nil
		return f, nil
	}
	var out []field
	var buf []byte
	quoted, inside, any := false, false, false
	c.start = c.line
	add := func() error {
		f := field{s: string(buf), quoted: quoted}
		if c.cp {
			s, err := charmap.Windows1251.NewDecoder().String(f.s)
			if err != nil {
				return err
			}
			f.s = s
		} else if !utf8.ValidString(f.s) {
			return fmt.Errorf("строка %d: это не UTF-8, выберите другую кодировку", c.start)
		}
		f.null = !quoted && (f.s == "NULL" || f.s == `\N`)
		out, buf, quoted = append(out, f), buf[:0], false
		return nil
	}
	for {
		b, err := c.r.ReadByte()
		if err == io.EOF {
			if inside {
				return nil, fmt.Errorf("строка %d: не закрыта кавычка", c.start)
			}
			if !any {
				return nil, io.EOF
			}
			err := add()
			return out, err
		}
		if err != nil {
			return nil, err
		}
		if inside {
			if b == '"' {
				if n, _ := c.r.Peek(1); len(n) > 0 && n[0] == '"' {
					_, _ = c.r.ReadByte()
					buf = append(buf, '"')
					continue
				}
				inside = false
				continue
			}
			if b == '\n' {
				c.line++
			}
			buf = append(buf, b)
			if len(buf) > maxField {
				return nil, fmt.Errorf("строка %d: слишком длинное значение, проверьте кавычки", c.start)
			}
			continue
		}
		switch b {
		case '"':
			if len(buf) == 0 && !quoted {
				quoted, inside, any = true, true, true
				continue
			}
			buf = append(buf, b)
		case c.delim:
			any = true
			if err := add(); err != nil {
				return nil, err
			}
			continue
		case '\r':
			if n, _ := c.r.Peek(1); len(n) > 0 && n[0] == '\n' {
				continue
			}
			fallthrough
		case '\n':
			c.line++
			if !any { // пустая строка файла
				c.start = c.line
				continue
			}
			err := add()
			return out, err
		default:
			buf = append(buf, b)
		}
		any = true
	}
}

type jsonReader struct {
	d    *json.Decoder
	arr  bool
	cols []string
	idx  map[string]int
	back [][]field
	n    int
	end  bool
	full bool // набор столбцов определён
}

func newJSONReader(r io.Reader, arr bool) (*jsonReader, error) {
	j := &jsonReader{d: json.NewDecoder(r), arr: arr, idx: map[string]int{}}
	j.d.UseNumber()
	if arr {
		if t, err := j.d.Token(); err != nil || t != json.Delim('[') {
			return nil, errors.New("ожидается список объектов JSON: [{…}, {…}]")
		}
	}
	for i := 0; i < 2000; i++ { // столбцы собираем по первым записям
		f, err := j.read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		j.back = append(j.back, f)
	}
	j.n, j.full = 0, true
	if len(j.cols) == 0 {
		return nil, errors.New("в файле нет записей")
	}
	return j, nil
}

func (j *jsonReader) names() []string { return j.cols }
func (j *jsonReader) at() int         { return j.n }

func (j *jsonReader) read() ([]field, error) {
	if j.end {
		return nil, io.EOF
	}
	if !j.d.More() {
		j.end = true
		if j.arr {
			if _, err := j.d.Token(); err != nil {
				return nil, fmt.Errorf("запись %d: файл обрывается", j.n+1)
			}
		}
		return nil, io.EOF
	}
	j.n++
	bad := func(err error) error { return fmt.Errorf("запись %d: %w", j.n, err) }
	if t, err := j.d.Token(); err != nil {
		return nil, bad(err)
	} else if t != json.Delim('{') {
		return nil, bad(errors.New("ожидается объект {…}"))
	}
	out := make([]field, len(j.cols))
	for i := range out {
		out[i].null = true
	}
	for j.d.More() {
		t, err := j.d.Token()
		if err != nil {
			return nil, bad(err)
		}
		k := t.(string)
		var raw json.RawMessage
		if err := j.d.Decode(&raw); err != nil {
			return nil, bad(err)
		}
		i, ok := j.idx[k]
		if !ok && j.full {
			return nil, bad(fmt.Errorf("поле %q не встречалось в первых 2000 записях; добавьте его в первую запись файла", k))
		}
		if !ok {
			i = len(j.cols)
			j.idx[k], j.cols, out = i, append(j.cols, k), append(out, field{})
		}
		f := field{quoted: true, s: string(raw)}
		switch raw[0] {
		case 'n':
			f = field{null: true}
		case '"':
			_ = json.Unmarshal(raw, &f.s)
		}
		out[i] = f
	}
	if _, err := j.d.Token(); err != nil {
		return nil, bad(err)
	}
	return out, nil
}

func (j *jsonReader) next() ([]field, error) {
	if len(j.back) > 0 {
		f := j.back[0]
		j.back = j.back[1:]
		j.n++
		for len(f) < len(j.cols) {
			f = append(f, field{null: true})
		}
		return f, nil
	}
	return j.read()
}

// PreviewRows читает начало файла и подбирает типы для новой таблицы.
func PreviewRows(engine string, o ImportRows, r io.Reader) (*Preview, error) {
	rr, err := o.open(r)
	if err != nil {
		return nil, err
	}
	p := &Preview{Format: o.Format, Delim: o.Delim, Charset: o.Charset, NoHead: o.NoHead, Names: rr.names(), Rows: [][]*string{}}
	vals := make([][]field, len(p.Names))
	for i := 0; i < 1000; i++ {
		f, err := rr.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		row := make([]*string, len(p.Names))
		for k := range p.Names {
			if k < len(f) {
				if !f[k].null {
					s := f[k].s
					if len(s) > 300 {
						s = clip(s, 300) + "…"
					}
					row[k] = &s
				}
				vals[k] = append(vals[k], f[k])
			}
		}
		if i < 20 {
			p.Rows = append(p.Rows, row)
		}
	}
	for i, n := range p.Names {
		p.Columns = append(p.Columns, &Column{Name: n, Type: guessType(engine, vals[i]), Null: true})
	}
	return p, nil
}

var (
	intRe  = regexp.MustCompile(`^-?(0|[1-9]\d{0,18})$`)
	decRe  = regexp.MustCompile(`^-?\d{1,20}[.,]\d{1,10}$`)
	dayRe  = regexp.MustCompile(`^(\d{4}-\d\d-\d\d|\d\d\.\d\d\.\d{4})$`)
	timeRe = regexp.MustCompile(`^(\d{4}-\d\d-\d\d|\d\d\.\d\d\.\d{4})[ T]\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:?\d\d)?$`)
	ruDate = regexp.MustCompile(`^(\d\d)\.(\d\d)\.(\d{4})`)
)

func guessType(engine string, v []field) string {
	isInt, isDec, isDay, isTime, isBool, n, long, big := true, true, true, true, true, 0, 0, false
	for _, f := range v {
		if f.null || f.s == "" {
			continue
		}
		n++
		long = max(long, utf8.RuneCountInString(f.s))
		i := intRe.MatchString(f.s)
		if i {
			x, err := strconv.ParseInt(f.s, 10, 64)
			big = big || x > 1<<31-1 || x < -1<<31
			i = err == nil
		}
		isInt = isInt && i
		isDec = isDec && (i || decRe.MatchString(f.s))
		isDay = isDay && dayRe.MatchString(f.s)
		isTime = isTime && (dayRe.MatchString(f.s) || timeRe.MatchString(f.s))
		isBool = isBool && (f.s == "true" || f.s == "false")
	}
	my := engine == MySQL
	switch {
	case n == 0:
	case isInt && big:
		return "bigint"
	case isInt:
		return map[bool]string{true: "int", false: "integer"}[my]
	case isDec:
		return map[bool]string{true: "decimal(20,6)", false: "numeric"}[my]
	case isDay:
		return "date"
	case isTime:
		return map[bool]string{true: "datetime", false: "timestamp"}[my]
	case isBool:
		return map[bool]string{true: "tinyint(1)", false: "boolean"}[my]
	}
	if my && long <= 200 {
		return "varchar(255)"
	}
	if my && long > 10000 {
		return "longtext"
	}
	return "text"
}

// put добавляет значение файла, приведённое к столбцу.
func (b *builder) put(c *Column, f field) error {
	if f.null {
		b.w("NULL")
		return nil
	}
	s := f.s
	txt := c.Kind == kText || c.Kind == kEnum || c.Kind == kSet
	if s == "" && (!f.quoted || !txt && c.Kind != kBin) {
		switch {
		case c.Null:
			b.w("NULL")
		case txt || c.Kind == kBin:
			b.arg("")
		default:
			b.w("DEFAULT")
		}
		return nil
	}
	switch c.Kind {
	case kInt, kDec, kFloat:
		if s = strings.TrimSpace(s); decRe.MatchString(s) {
			s = strings.Replace(s, ",", ".", 1)
		}
		if b.engine == MySQL && (s == "true" || s == "false") {
			s = map[string]string{"true": "1", "false": "0"}[s]
		}
		if !numRe.MatchString(s) && !(b.engine == Postgres && c.Kind != kInt) { // NaN и Infinity
			return fmt.Errorf("столбец %s: %q не число", c.Name, clip(s, 60))
		}
	case kDate:
		s = ruDate.ReplaceAllString(strings.TrimSpace(s), "$3-$2-$1")
		if b.engine == MySQL && timeRe.MatchString(s) {
			s = strings.TrimSuffix(strings.Replace(s, "T", " ", 1), "Z")
		}
	case kBin:
		if !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, `\x`) {
			b.arg([]byte(s))
			return nil
		}
		return b.val(c, s[2:])
	}
	v := s
	return b.value(c, Val{V: &v})
}

// LoadRows загружает файл одной транзакцией. progress получает число прочитанных строк.
func (m *Manager) LoadRows(ctx context.Context, engine string, o ImportRows, r io.Reader, progress func(int64)) (read, wrote int64, err error) {
	rr, err := o.open(r)
	if err != nil {
		return 0, 0, err
	}
	names := rr.names()
	if len(o.Map) != len(names) {
		return 0, 0, errors.New("файл изменился: откройте его заново")
	}
	created := false
	if len(o.Create) > 0 {
		d := DDL{Op: "create", Ref: o.Ref, Columns: o.Create, Primary: &o.Primary}
		p, e := m.PlanDDL(ctx, engine, d)
		if e != nil {
			return 0, 0, e
		}
		if e := m.RunPlan(ctx, engine, d, p, io.Discard); e != nil {
			return 0, 0, e
		}
		created = true
		defer func() { // пустая таблица после неудачи только мешает попробовать ещё раз
			if err != nil {
				d := DDL{Op: "drop", Type: "table", Ref: o.Ref}
				c := context.WithoutCancel(ctx)
				if p, e := m.PlanDDL(c, engine, d); e == nil {
					_ = m.RunPlan(c, engine, d, p, io.Discard)
				}
			}
		}()
	}
	t, err := m.target(ctx, engine, o.Ref)
	if err != nil {
		return 0, 0, err
	}
	by := colMap(t.cols)
	var src []int
	var cols []*Column
	var l []string
	over := ""
	for i, n := range o.Map {
		if n == "" {
			continue
		}
		c := by[n]
		if c == nil || c.Generated != "" {
			return 0, 0, fmt.Errorf("в столбец %q загрузить нельзя", n)
		}
		if slices.Contains(l, n) {
			return 0, 0, fmt.Errorf("столбец %s выбран дважды", n)
		}
		src, cols, l = append(src, i), append(cols, c), append(l, n)
		if engine == Postgres && c.Auto && c.Extra != "" {
			over = " OVERRIDING SYSTEM VALUE"
		}
	}
	if len(cols) == 0 {
		return 0, 0, errors.New("выберите хотя бы один столбец")
	}
	head := "INSERT INTO " + o.Ref.sql(engine) + " (" + strings.Join(func() []string {
		q := make([]string, len(l))
		for i := range l {
			q[i] = Quote(engine, l[i])
		}
		return q
	}(), ", ") + ")" + over + " VALUES "
	tail, err := conflictSQL(engine, o.Conflict, t, l)
	if err != nil {
		return 0, 0, err
	}
	var batch [][]field
	var at []int
	size := 0
	err = m.write(ctx, engine, o.DB, func(exec execFn) error {
		if o.Clear && !created {
			if _, err := exec("DELETE FROM "+o.Ref.sql(engine), nil); err != nil {
				return err
			}
		}
		build := func(rows [][]field, at []int) (string, error) {
			b := &builder{engine: engine, literal: true}
			b.w(head)
			for i, f := range rows {
				if i > 0 {
					b.w(",")
				}
				b.w("(")
				for k, j := range src {
					if k > 0 {
						b.w(",")
					}
					v := field{null: true}
					if j < len(f) {
						v = f[j]
					}
					if err := b.put(cols[k], v); err != nil {
						return "", fmt.Errorf("строка %d: %w", at[i], err)
					}
				}
				b.w(")")
			}
			b.w(tail)
			return b.sb.String(), nil
		}
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			q, err := build(batch, at)
			if err != nil {
				return err
			}
			if engine == Postgres {
				if _, err := exec("SAVEPOINT gsp", nil); err != nil {
					return err
				}
			}
			n, err := exec(q, nil)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				if engine == Postgres {
					if _, e := exec("ROLLBACK TO gsp", nil); e != nil {
						return err
					}
				}
				for i := range batch { // ищем строку, которая не подошла
					q, _ := build(batch[i:i+1], at[i:i+1])
					if _, e := exec(q, nil); e != nil {
						return fmt.Errorf("строка %d: %s", at[i], ErrText(e))
					}
				}
				return err
			}
			if o.Conflict == "update" && engine == MySQL {
				n = int64(len(batch)) // изменённая строка считается за две
			}
			wrote += n
			batch, at, size = batch[:0], at[:0], 0
			progress(read)
			return nil
		}
		for {
			f, err := rr.next()
			if err == io.EOF {
				return flush()
			}
			if err != nil {
				return err
			}
			if len(f) > len(names) {
				if _, ok := rr.(*jsonReader); !ok {
					return fmt.Errorf("строка %d: значений %d, а столбцов %d. Проверьте разделитель", rr.at(), len(f), len(names))
				}
			}
			read++
			batch, at = append(batch, f), append(at, rr.at())
			for _, x := range f {
				size += len(x.s)
			}
			if len(batch) >= 500 || size > 512<<10 {
				if err := flush(); err != nil {
					return err
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	})
	if err == nil && engine == Postgres { // номера вставлены из файла: счётчик должен идти дальше них
		for _, c := range cols {
			if c.Auto {
				ref := o.Ref.sql(engine)
				q := fmt.Sprintf("SELECT setval(pg_get_serial_sequence(%s, %s), GREATEST((SELECT COALESCE(MAX(%s), 0) FROM %s), 1))", Literal(engine, ref), Literal(engine, c.Name), Quote(engine, c.Name), ref)
				_ = m.write(ctx, engine, o.DB, func(exec execFn) error { _, err := exec(q, nil); return err })
			}
		}
	}
	return read, wrote, err
}

func conflictSQL(engine, mode string, t *target, cols []string) (string, error) {
	switch mode {
	case "", "stop":
		return "", nil
	case "skip", "update":
	default:
		return "", errors.New("неизвестное решение для совпавших ключей")
	}
	if engine == Postgres && mode == "skip" {
		return " ON CONFLICT DO NOTHING", nil
	}
	if len(t.key) == 0 {
		return "", errors.New("у таблицы нет ключа: совпадения определить нельзя")
	}
	for _, k := range t.key {
		if engine == Postgres && !slices.Contains(cols, k) {
			return "", fmt.Errorf("чтобы обновлять строки, загрузите и столбец ключа %s", k)
		}
	}
	var set []string
	for _, c := range cols {
		if slices.Contains(t.key, c) {
			continue
		}
		q := Quote(engine, c)
		if engine == MySQL {
			set = append(set, q+"=VALUES("+q+")")
		} else {
			set = append(set, q+"=EXCLUDED."+q)
		}
	}
	if engine == MySQL {
		if mode == "skip" || len(set) == 0 { // INSERT IGNORE спрятал бы и другие ошибки
			q := Quote(engine, t.key[0])
			set = []string{q + "=" + q}
		}
		return " ON DUPLICATE KEY UPDATE " + strings.Join(set, ", "), nil
	}
	if len(set) == 0 {
		return " ON CONFLICT DO NOTHING", nil
	}
	return " ON CONFLICT (" + names(engine, t.key) + ") DO UPDATE SET " + strings.Join(set, ", "), nil
}
