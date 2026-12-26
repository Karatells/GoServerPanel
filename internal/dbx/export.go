package dbx

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

// Выгрузка строк потоком: таблицы, отобранные строки, результат запроса.

type Export struct {
	Ref
	Tables  []Ref    `json:"tables"` // несколько таблиц: архив ZIP или листы XLSX
	Format  string   `json:"format"` // csv, tsv, json, jsonl, xlsx, insert
	Cols    []string `json:"cols"`
	Filter  Filter   `json:"filter"`
	Sort    []Sort   `json:"sort"`
	Keys    []string `json:"keys"` // метки выделенных строк
	SQL     string   `json:"sql"`
	Delim   string   `json:"delim"`
	Charset string   `json:"charset"` // utf8 (по умолчанию), utf8bom, cp1251
	NoHead  bool     `json:"no_head"`
	Raw     bool     `json:"raw"` // не защищать от формул Excel
}

type rowWriter interface {
	begin(name string, cols []*Column) error
	row(v [][]byte) error
	end() error // конец таблицы
	close() error
}

// Export пишет строки в w. Ошибка посреди потока означает, что файл неполный.
func (m *Manager) Export(ctx context.Context, engine string, e Export, w io.Writer) error {
	if err := m.checkEngine(engine); err != nil {
		return err
	}
	tables := e.Tables
	if len(tables) == 0 {
		tables = []Ref{e.Ref}
	}
	for i := range tables {
		tables[i].DB = e.DB
	}
	if e.Format == "xlsx" {
		x := newXLSX(w)
		x.engine = engine
		x.head = !e.NoHead
		for _, r := range tables {
			if err := m.exportOne(ctx, engine, e, r, x); err != nil {
				return err
			}
		}
		return x.close()
	}
	bw := bufio.NewWriterSize(w, 1<<16)
	if len(tables) == 1 {
		o, err := e.writer(engine, bw)
		if err != nil {
			return err
		}
		if err := m.exportOne(ctx, engine, e, tables[0], o); err != nil {
			return err
		}
		if err := o.close(); err != nil {
			return err
		}
		return bw.Flush()
	}
	z := zip.NewWriter(bw)
	used := map[string]bool{}
	for _, r := range tables {
		name := fileName(r)
		for i := 2; used[strings.ToLower(name)]; i++ {
			name = fileName(r) + " (" + strconv.Itoa(i) + ")"
		}
		used[strings.ToLower(name)] = true
		f, err := z.CreateHeader(&zip.FileHeader{Name: name + "." + e.Ext(), Method: zip.Deflate, Modified: time.Now()})
		if err != nil {
			return err
		}
		o, err := e.writer(engine, f)
		if err != nil {
			return err
		}
		if err := m.exportOne(ctx, engine, e, r, o); err != nil {
			return fmt.Errorf("%s: %w", r.Name, err)
		}
		if err := o.close(); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return bw.Flush()
}

func fileName(r Ref) string {
	s := r.Name
	if r.Schema != "" && r.Schema != "public" {
		s = r.Schema + "." + s
	}
	return strings.Map(func(c rune) rune {
		if c < ' ' || strings.ContainsRune(`/\:*?"<>|`, c) {
			return '_'
		}
		return c
	}, s)
}

// Ext — расширение файла одной таблицы.
func (e Export) Ext() string {
	if e.Format == "insert" {
		return "sql"
	}
	return e.Format
}

func (m *Manager) exportOne(ctx context.Context, engine string, e Export, r Ref, o rowWriter) error {
	if e.SQL != "" {
		if l := Split(engine, e.SQL); len(l) != 1 {
			return errors.New("выгрузить можно результат одного запроса")
		} else {
			e.SQL = l[0].Text
		}
		head := func(c []*Column) error {
			if len(c) == 0 {
				return errors.New("этот запрос не возвращает строк")
			}
			for _, x := range c {
				if x.Kind == kBit && engine == MySQL {
					x.exotic = "bit"
				}
			}
			return o.begin(strOr(r.Name, "query"), c)
		}
		var err error
		if engine == MySQL {
			err = m.streamMySQL(ctx, r.DB, e.SQL, nil, head, o.row)
		} else {
			err = m.streamPG(ctx, r.DB, e.SQL, nil, head, o.row)
		}
		if err != nil {
			return err
		}
		return o.end()
	}
	t, err := m.target(ctx, engine, r)
	if err != nil {
		return err
	}
	cols := t.cols
	if len(e.Cols) > 0 {
		if cols = pick(t.cols, e.Cols); len(cols) != len(e.Cols) {
			return errors.New("структура таблицы изменилась: обновите страницу")
		}
	}
	insert := e.Format == "insert"
	if insert {
		var l []*Column
		for _, c := range cols {
			if c.Generated == "" {
				l = append(l, c)
			}
		}
		cols = l
	}
	b := &builder{engine: engine, literal: e.Filter.raw(engine)}
	b.w("SELECT ")
	for i, c := range cols {
		if i > 0 {
			b.w(", ")
		}
		n := b.col(c, false)
		switch {
		case engine == Postgres:
			n += "::text"
		case c.Kind == kBit:
			n += "+0"
		case c.Kind == kGeo && !insert:
			n = "ST_AsText(" + n + ")"
		}
		b.w(n)
	}
	b.w(" FROM ", r.sql(engine), " t")
	by := colMap(t.cols)
	if len(e.Keys) > 0 {
		ids := b.idents(t.cols, t.key, t.ctid)
		b.w(" WHERE ")
		for i, k := range e.Keys {
			if i > 0 {
				b.w(" OR ")
			}
			b.w("(")
			if err := b.byMark(ids, k); err != nil {
				return err
			}
			b.w(")")
		}
	} else if _, err := b.where(by, e.Filter); err != nil {
		return err
	}
	for i, s := range e.Sort {
		c := by[s.Col]
		if c == nil {
			return fmt.Errorf("нет столбца %q", s.Col)
		}
		b.w(map[bool]string{true: " ORDER BY ", false: ", "}[i == 0], b.col(c, c.noOrder(engine)), map[bool]string{true: " DESC", false: ""}[s.Desc])
	}
	name := fileName(r)
	if x, ok := o.(*insertWriter); ok {
		x.table = Ref{Schema: r.Schema, Name: r.Name}.short(engine)
	}
	if err := o.begin(name, cols); err != nil {
		return err
	}
	if err := m.query(ctx, engine, r.DB, b.sb.String(), b.args, o.row); err != nil {
		return err
	}
	return o.end()
}

// short — имя без базы: выгрузку загружают и в другую базу.
func (r Ref) short(engine string) string {
	if engine == Postgres && r.Schema != "" && r.Schema != "public" {
		return Quote(engine, r.Schema) + "." + Quote(engine, r.Name)
	}
	return Quote(engine, r.Name)
}

func (e Export) writer(engine string, w io.Writer) (rowWriter, error) {
	switch e.Format {
	case "csv", "tsv":
		d := e.Delim
		if e.Format == "tsv" {
			d = "\t"
		} else if d == "" {
			d = ","
		}
		if len(d) != 1 || strings.ContainsAny(d, "\"\r\n") {
			return nil, errors.New("разделитель — один знак")
		}
		o := &csvWriter{engine: engine, w: w, delim: d[0], head: !e.NoHead, raw: e.Raw}
		switch e.Charset {
		case "cp1251":
			o.enc = encoding.ReplaceUnsupported(charmap.Windows1251.NewEncoder())
		case "utf8bom":
			o.bom = true
		case "", "utf8":
		default:
			return nil, errors.New("неизвестная кодировка")
		}
		return o, nil
	case "json", "jsonl":
		return &jsonWriter{engine: engine, w: w, lines: e.Format == "jsonl"}, nil
	case "insert":
		return &insertWriter{engine: engine, w: w, table: "query"}, nil
	}
	return nil, fmt.Errorf("неизвестный формат %q", e.Format)
}

// text — значение для человека: двоичное шестнадцатеричной записью.
func text(engine string, c *Column, v []byte) []byte {
	switch {
	case c.exotic == "bit":
		return bitText(v)
	case c.Kind == kBin && engine == MySQL:
		return append([]byte("0x"), hex.EncodeToString(v)...)
	}
	return v
}

type csvWriter struct {
	engine    string
	w         io.Writer
	enc       *encoding.Encoder
	delim     byte
	head, raw bool
	bom       bool
	cols      []*Column
	buf       []byte
}

func (o *csvWriter) put(v []byte, last bool) {
	quote := len(v) == 0
	for _, c := range v {
		if c == o.delim || c == '"' || c == '\n' || c == '\r' {
			quote = true
			break
		}
	}
	quote = quote || string(v) == "NULL" || string(v) == `\N` || len(v) > 0 && (v[0] == ' ' || v[len(v)-1] == ' ')
	if quote {
		o.buf = append(o.buf, '"')
		for _, c := range v {
			if c == '"' {
				o.buf = append(o.buf, '"')
			}
			o.buf = append(o.buf, c)
		}
		o.buf = append(o.buf, '"')
	} else {
		o.buf = append(o.buf, v...)
	}
	o.sep(last)
}

func (o *csvWriter) sep(last bool) {
	if last {
		o.buf = append(o.buf, '\r', '\n')
	} else {
		o.buf = append(o.buf, o.delim)
	}
}

func (o *csvWriter) flush() error {
	b := o.buf
	if o.enc != nil {
		var err error
		if b, err = o.enc.Bytes(b); err != nil {
			return err
		}
	}
	_, err := o.w.Write(b)
	o.buf = o.buf[:0]
	return err
}

func (o *csvWriter) begin(_ string, cols []*Column) error {
	o.cols = cols
	if o.bom {
		o.buf = append(o.buf, "\ufeff"...)
	}
	if o.head {
		for i, c := range cols {
			o.put(o.safe(c.Name, &Column{Kind: kText}), i == len(cols)-1)
		}
	}
	return o.flush()
}

// safe: текст, похожий на формулу, Excel выполнил бы. Число со знаком — не формула.
func (o *csvWriter) safe(s string, c *Column) []byte {
	if !o.raw && s != "" && strings.IndexByte("=+-@\t\r", s[0]) >= 0 && !numRe.MatchString(s) && c.Kind != kInt && c.Kind != kDec && c.Kind != kFloat {
		return []byte("'" + s)
	}
	return []byte(s)
}

// NULL — пустое поле без кавычек, пустая строка — "".
func (o *csvWriter) row(v [][]byte) error {
	for i, c := range o.cols {
		last := i == len(o.cols)-1
		if v[i] == nil {
			if len(o.cols) == 1 {
				o.buf = append(o.buf, "NULL"...) // пустую строку файла читатели пропускают
			}
			o.sep(last)
			continue
		}
		o.put(o.safe(string(text(o.engine, c, v[i])), c), last)
	}
	return o.flush()
}
func (o *csvWriter) end() error   { return nil }
func (o *csvWriter) close() error { return nil }

type jsonWriter struct {
	engine string
	w      io.Writer
	lines  bool
	cols   []*Column
	names  [][]byte
	n      int64
	buf    bytes.Buffer
}

func jsonText(b *bytes.Buffer, s []byte) {
	e := json.NewEncoder(b)
	e.SetEscapeHTML(false)
	_ = e.Encode(strings.ToValidUTF8(string(s), "\ufffd"))
	b.Truncate(b.Len() - 1) // перевод строки
}

func (o *jsonWriter) begin(_ string, cols []*Column) error {
	o.cols, o.names = cols, nil
	used := map[string]bool{}
	for _, c := range cols {
		n := c.Name
		for i := 2; used[n]; i++ {
			n = c.Name + "_" + strconv.Itoa(i)
		}
		used[n] = true
		var b bytes.Buffer
		jsonText(&b, []byte(n))
		o.names = append(o.names, b.Bytes())
	}
	if !o.lines {
		_, err := io.WriteString(o.w, "[")
		return err
	}
	return nil
}

func (o *jsonWriter) row(v [][]byte) error {
	b := &o.buf
	b.Reset()
	if !o.lines {
		if o.n > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	o.n++
	b.WriteByte('{')
	for i, c := range o.cols {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(o.names[i])
		b.WriteByte(':')
		x := v[i]
		switch {
		case x == nil:
			b.WriteString("null")
			continue
		case (c.Kind == kInt || c.Kind == kDec || c.Kind == kFloat) && json.Valid(x):
			b.Write(x)
			continue
		case c.Kind == kBool && o.engine == Postgres && len(x) > 0:
			b.WriteString(strconv.FormatBool(x[0] == 't'))
			continue
		case c.Kind == kJSON && json.Valid(x):
			if json.Compact(b, x) == nil {
				continue
			}
		}
		jsonText(b, text(o.engine, c, x))
	}
	b.WriteByte('}')
	if o.lines {
		b.WriteByte('\n')
	}
	_, err := o.w.Write(b.Bytes())
	return err
}

func (o *jsonWriter) end() error {
	if o.lines {
		return nil
	}
	_, err := io.WriteString(o.w, "\n]\n")
	return err
}
func (o *jsonWriter) close() error { return nil }

type insertWriter struct {
	engine, table, head string
	w                   io.Writer
	cols                []*Column
	buf                 []byte
	n                   int
}

const insertBytes = 512 << 10

func (o *insertWriter) begin(_ string, cols []*Column) error {
	o.cols = cols
	l := make([]string, len(cols))
	over := ""
	for i, c := range cols {
		l[i] = c.Name
		if o.engine == Postgres && c.Auto && c.Extra != "" {
			over = " OVERRIDING SYSTEM VALUE"
		}
	}
	o.head = "INSERT INTO " + o.table + " (" + names(o.engine, l) + ")" + over + " VALUES\n"
	return nil
}

func (o *insertWriter) row(v [][]byte) error {
	if o.n == 0 {
		o.buf = append(o.buf, o.head...)
	} else {
		o.buf = append(o.buf, ",\n"...)
	}
	o.n++
	o.buf = append(o.buf, '(')
	for i, c := range o.cols {
		if i > 0 {
			o.buf = append(o.buf, ", "...)
		}
		x := v[i]
		switch {
		case x == nil:
			o.buf = append(o.buf, "NULL"...)
		case (c.Kind == kInt || c.Kind == kDec || c.Kind == kFloat || c.Kind == kBit && o.engine == MySQL && c.exotic == "") && numRe.Match(x):
			o.buf = append(o.buf, x...)
		case o.engine == MySQL && (c.Kind == kBin || c.Kind == kGeo || c.exotic == "bit"):
			o.buf = append(o.buf, Literal(MySQL, x)...)
		case o.engine == MySQL && !utf8.Valid(x):
			o.buf = append(o.buf, Literal(MySQL, x)...)
		default:
			o.buf = append(o.buf, Literal(o.engine, string(x))...)
		}
	}
	o.buf = append(o.buf, ')')
	if len(o.buf) > insertBytes || o.n >= 1000 {
		return o.end()
	}
	return nil
}

func (o *insertWriter) end() error {
	if o.n == 0 {
		return nil
	}
	o.buf = append(o.buf, ";\n"...)
	_, err := o.w.Write(o.buf)
	o.buf, o.n = o.buf[:0], 0
	return err
}
func (o *insertWriter) close() error { return nil }

// ---------- XLSX ----------

const (
	xlsxRows = 1_048_576
	xlsxCols = 16_384
	xlsxText = 32_767
)

type xlsxWriter struct {
	engine string
	z      *zip.Writer
	f      *bufio.Writer
	head   bool
	names  []string
	base   string
	part   int
	cols   []*Column
	n      int
}

func newXLSX(w io.Writer) *xlsxWriter { return &xlsxWriter{z: zip.NewWriter(w)} }

func (x *xlsxWriter) file(name string) error {
	f, err := x.z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
	x.f = bufio.NewWriterSize(f, 1<<16)
	return err
}

func (x *xlsxWriter) begin(name string, cols []*Column) error {
	if len(cols) > xlsxCols {
		return errors.New("в XLSX не больше 16 384 столбцов")
	}
	x.base, x.cols, x.part = name, cols, 0
	return x.sheet()
}

// sheet открывает следующий лист: строки, которые не поместились, продолжаются на нём.
func (x *xlsxWriter) sheet() error {
	x.part++
	clean := strings.Map(func(c rune) rune {
		if strings.ContainsRune(`[]:*?/\'`, c) || c < ' ' {
			return '_'
		}
		return c
	}, x.base)
	tail := ""
	if x.part > 1 {
		tail = " " + strconv.Itoa(x.part)
	}
	name := ""
	for i := 1; ; i++ {
		if i > 1 {
			tail += "~" + strconv.Itoa(i)
		}
		r := []rune(clean)
		if n := 31 - len([]rune(tail)); len(r) > n {
			r = r[:n]
		}
		name = string(r) + tail
		dup := false
		for _, o := range x.names {
			dup = dup || strings.EqualFold(o, name)
		}
		if !dup {
			break
		}
	}
	x.names = append(x.names, name)
	if err := x.file("xl/worksheets/sheet" + strconv.Itoa(len(x.names)) + ".xml"); err != nil {
		return err
	}
	x.f.WriteString(xmlHead + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	if x.head {
		x.f.WriteString(`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	}
	x.f.WriteString("<sheetData>")
	x.n = 0
	if x.head {
		x.f.WriteString("<row>")
		for _, c := range x.cols {
			x.str(c.Name, true)
		}
		x.f.WriteString("</row>")
		x.n = 1
	}
	return nil
}

const xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

func (x *xlsxWriter) str(s string, bold bool) {
	x.f.WriteString(`<c t="inlineStr"`)
	if bold {
		x.f.WriteString(` s="1"`)
	}
	x.f.WriteString(`><is><t xml:space="preserve">`)
	n := 0
	for _, r := range s {
		if n += utf16Len(r); n > xlsxText {
			break
		}
		switch {
		case r == '<':
			x.f.WriteString("&lt;")
		case r == '>':
			x.f.WriteString("&gt;")
		case r == '&':
			x.f.WriteString("&amp;")
		case r == '\r':
			x.f.WriteString("&#13;")
		case r < ' ' && r != '\t' && r != '\n', r == 0xfffe, r == 0xffff:
			x.f.WriteRune('\ufffd')
		default:
			x.f.WriteRune(r)
		}
	}
	x.f.WriteString("</t></is></c>")
}

func utf16Len(r rune) int {
	if r > 0xffff {
		return 2
	}
	return 1
}

func (x *xlsxWriter) row(v [][]byte) error {
	if x.n >= xlsxRows {
		if err := x.end(); err != nil {
			return err
		}
		if err := x.sheet(); err != nil {
			return err
		}
	}
	x.n++
	x.f.WriteString("<row>")
	for i, c := range x.cols {
		s := v[i]
		switch {
		case s == nil:
			x.f.WriteString("<c/>")
		case (c.Kind == kInt || c.Kind == kDec || c.Kind == kFloat) && len(s) <= 15 && json.Valid(s): // дальше Excel теряет цифры
			x.f.WriteString("<c><v>")
			x.f.Write(s)
			x.f.WriteString("</v></c>")
		default:
			x.str(string(text(x.engine, c, s)), false)
		}
	}
	_, err := x.f.WriteString("</row>")
	return err
}

func (x *xlsxWriter) end() error {
	x.f.WriteString("</sheetData></worksheet>")
	return x.f.Flush()
}

func (x *xlsxWriter) close() error {
	var types, sheets, rels strings.Builder
	for i, n := range x.names {
		k := strconv.Itoa(i + 1)
		types.WriteString(`<Override PartName="/xl/worksheets/sheet` + k + `.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`)
		sheets.WriteString(`<sheet name="` + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(n) + `" sheetId="` + k + `" r:id="rId` + k + `"/>`)
		rels.WriteString(`<Relationship Id="rId` + k + `" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet` + k + `.xml"/>`)
	}
	const pkg, doc = "http://schemas.openxmlformats.org/package/2006/", "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	const main = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	for _, p := range [][2]string{
		{"xl/workbook.xml", `<workbook xmlns="` + main + `" xmlns:r="` + doc + `"><sheets>` + sheets.String() + `</sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", `<Relationships xmlns="` + pkg + `relationships">` + rels.String() + `<Relationship Id="rIdS" Type="` + doc + `/styles" Target="styles.xml"/></Relationships>`},
		{"xl/styles.xml", `<styleSheet xmlns="` + main + `"><fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts><fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills><borders count="1"><border/></borders><cellStyleXfs count="1"><xf/></cellStyleXfs><cellXfs count="2"><xf/><xf fontId="1" applyFont="1"/></cellXfs></styleSheet>`},
		{"_rels/.rels", `<Relationships xmlns="` + pkg + `relationships"><Relationship Id="rId1" Type="` + doc + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"[Content_Types].xml", `<Types xmlns="` + pkg + `content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` + types.String() + `</Types>`},
	} {
		if err := x.file(p[0]); err != nil {
			return err
		}
		x.f.WriteString(xmlHead + p[1])
		if err := x.f.Flush(); err != nil {
			return err
		}
	}
	return x.z.Close()
}
