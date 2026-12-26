package dbx

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Деление текста на запросы. Полного разбора SQL здесь нет: нужны границы запросов, слова, строки и скобки.

type tokKind byte

const (
	tkSpace tokKind = iota
	tkComment
	tkHint   // /*! … */ — MySQL выполняет содержимое
	tkString // 'строка', $$строка$$; в MySQL и "строка"
	tkIdent  // имя в кавычках
	tkWord
	tkNum
	tkPunct
)

type token struct {
	kind       tokKind
	start, end int
	open       bool // кавычка или комментарий не закрыты
}

func isWordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isBlank(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' }

// lex читает одну лексему с места i.
func lex(engine string, s []byte, i int) token {
	c, my, n := s[i], engine == MySQL, len(s)
	at := func(k int) byte {
		if k < n {
			return s[k]
		}
		return 0
	}
	quoted := func(from int, q byte, back bool) (int, bool) {
		for j := from; j < n; j++ {
			switch {
			case back && s[j] == '\\':
				j++
			case s[j] == q:
				if at(j+1) != q {
					return j + 1, false
				}
				j++
			}
		}
		return n, true
	}
	line := func() token {
		if j := bytes.IndexByte(s[i:], '\n'); j >= 0 {
			return token{tkComment, i, i + j, false}
		}
		return token{tkComment, i, n, false}
	}
	switch {
	case isBlank(c):
		j := i
		for j < n && isBlank(s[j]) {
			j++
		}
		return token{tkSpace, i, j, false}
	case c == '-' && at(i+1) == '-' && (!my || i+2 >= n || s[i+2] <= ' '):
		return line()
	case my && c == '#':
		return line()
	case c == '/' && at(i+1) == '*':
		k := tkComment
		if my && (at(i+2) == '!' || at(i+2) == 'M' && at(i+3) == '!') {
			k = tkHint
		}
		depth := 1
		for j := i + 2; j < n; j++ {
			if s[j] == '*' && at(j+1) == '/' {
				j++
				if depth--; depth == 0 {
					return token{k, i, j + 1, false}
				}
			} else if !my && s[j] == '/' && at(j+1) == '*' {
				depth++
				j++
			}
		}
		return token{k, i, n, true}
	case c == '\'':
		e, open := quoted(i+1, c, my)
		return token{tkString, i, e, open}
	case c == '"':
		e, open := quoted(i+1, c, my)
		if my {
			return token{tkString, i, e, open}
		}
		return token{tkIdent, i, e, open}
	case my && c == '`':
		e, open := quoted(i+1, c, false)
		return token{tkIdent, i, e, open}
	case !my && c == '$':
		j := i + 1
		for j < n && isWordByte(s[j]) && s[j] != '$' && (j > i+1 || !isDigit(s[j])) {
			j++
		}
		if j < n && s[j] == '$' {
			tag := s[i : j+1]
			if e := bytes.Index(s[j+1:], tag); e >= 0 {
				return token{tkString, i, j + 1 + e + len(tag), false}
			}
			return token{tkString, i, n, true}
		}
		if isDigit(at(i + 1)) {
			for j = i + 1; j < n && isDigit(s[j]); j++ {
			}
			return token{tkWord, i, j, false}
		}
		return token{tkPunct, i, i + 1, false}
	case isDigit(c) || c == '.' && isDigit(at(i+1)):
		j := i + 1
		for j < n && (isWordByte(s[j]) || s[j] == '.' || (s[j] == '+' || s[j] == '-') && (s[j-1] == 'e' || s[j-1] == 'E') && isDigit(at(j+1))) {
			j++
		}
		return token{tkNum, i, j, false}
	case isWordByte(c):
		// префиксы строк: E'..', N'..', B'..', X'..', U&'..'
		if q := at(i + 1); q == '\'' && strings.IndexByte("eEnNbBxX", c) >= 0 {
			e, open := quoted(i+2, '\'', my || c == 'e' || c == 'E')
			return token{tkString, i, e, open}
		}
		j := i
		for j < n && isWordByte(s[j]) {
			j++
		}
		return token{tkWord, i, j, false}
	}
	_, w := utf8.DecodeRune(s[i:])
	return token{tkPunct, i, i + w, false}
}

// Stmt — один запрос. Комментарии перед ним в текст не входят.
type Stmt struct {
	Text string
	Line int // номер первой строки в исходном тексте, с 1
	from int // байты в исходном тексте
	end  int // вместе с разделителем
	toks []token
}

const headToks = 24

// splitter находит запросы по одному. При чтении из потока (last == false) просит больше данных, если запрос обрывается на краю.
type splitter struct {
	engine string
	delim  string // разделитель MySQL, меняется командой DELIMITER
	brief  bool   // хранить только начало разбора: у INSERT на мегабайты лексем слишком много
}

func newSplitter(engine string) *splitter { return &splitter{engine: engine, delim: ";"} }

// next возвращает запрос, который начинается не раньше pos. ok == false: запросов больше нет; more: данных не хватило.
func (sp *splitter) next(s []byte, pos int, last bool) (st Stmt, ok, more bool) {
	start, end := -1, pos
	depth, routine := 0, false
	var toks []token
	var prev, word string
	n := 0
	done := func(e, next int) Stmt {
		return Stmt{Text: string(s[start:e]), from: start, end: next, toks: toks}
	}
	for i := pos; i < len(s); {
		if start < 0 && sp.engine == MySQL {
			if d, e, found := delimiterCmd(s, i); found {
				if e == len(s) && !last {
					return st, false, true
				}
				if d != "" {
					sp.delim = d
				}
				i = e
				continue
			}
		}
		if bytes.HasPrefix(s[i:], []byte(sp.delim)) && depth == 0 {
			if start < 0 { // пустой запрос
				i += len(sp.delim)
				continue
			}
			return done(end, i+len(sp.delim)), true, false
		}
		t := lex(sp.engine, s, i)
		if t.kind == tkPunct || t.kind == tkWord && sp.delim != ";" {
			if j := bytes.Index(s[i:t.end], []byte(sp.delim)); j > 0 {
				t.end = i + j // разделитель вплотную к слову: END$$
			}
		}
		if t.end == len(s) && !last {
			return st, false, true
		}
		i = t.end
		if t.kind == tkSpace || t.kind == tkComment {
			continue
		}
		if start < 0 {
			start = t.start
		}
		end = t.end
		if !sp.brief || len(toks) < headToks {
			toks = append(toks, t)
		}
		if t.kind != tkWord {
			prev = ""
			continue
		}
		// Тело процедуры BEGIN … END содержит точки с запятой. DELIMITER тогда необязателен.
		if n++; n > 400 && !routine || t.end-t.start > 12 {
			prev = ""
			continue
		}
		word = strings.ToUpper(string(s[t.start:t.end]))
		switch word {
		case "PROCEDURE", "FUNCTION", "TRIGGER", "EVENT", "PACKAGE":
			routine = routine || headWord(s, toks) == "CREATE"
		case "ATOMIC":
			if routine && sp.engine == Postgres && prev == "BEGIN" {
				depth++
			}
		case "BEGIN":
			if routine && sp.engine == MySQL {
				depth++
			}
		case "CASE":
			if depth > 0 && prev != "END" {
				depth++
			}
		case "END":
			if depth > 0 {
				w, whole := peekWord(sp.engine, s, i)
				if !whole && !last {
					return st, false, true
				}
				switch w {
				case "IF", "LOOP", "WHILE", "REPEAT", "FOR":
				default:
					depth--
				}
			}
		}
		prev = word
	}
	if !last {
		return st, false, true
	}
	if start < 0 {
		return st, false, false
	}
	return done(end, len(s)), true, false
}

func headWord(s []byte, toks []token) string {
	if len(toks) == 0 || toks[0].kind != tkWord {
		return ""
	}
	return strings.ToUpper(string(s[toks[0].start:toks[0].end]))
}

func peekWord(engine string, s []byte, i int) (w string, whole bool) {
	for i < len(s) {
		t := lex(engine, s, i)
		if t.kind == tkSpace || t.kind == tkComment {
			i = t.end
			continue
		}
		if t.kind != tkWord {
			return "", true
		}
		return strings.ToUpper(string(s[t.start:t.end])), t.end < len(s)
	}
	return "", false
}

// delimiterCmd распознаёт строку «DELIMITER $$» клиента mysql.
func delimiterCmd(s []byte, i int) (delim string, end int, ok bool) {
	const w = "DELIMITER"
	if len(s)-i < len(w) || !strings.EqualFold(string(s[i:i+len(w)]), w) || i+len(w) < len(s) && !isBlank(s[i+len(w)]) {
		return "", 0, false
	}
	end = len(s)
	if j := bytes.IndexByte(s[i:], '\n'); j >= 0 {
		end = i + j
	}
	f := strings.Fields(string(s[i+len(w) : end]))
	if len(f) > 0 {
		delim = f[0]
	}
	return delim, end, true
}

// Split делит текст на запросы.
func Split(engine, text string) []Stmt {
	s, sp := []byte(text), newSplitter(engine)
	var out []Stmt
	line, at := 1, 0
	for pos := 0; ; {
		st, ok, _ := sp.next(s, pos, true)
		if !ok {
			return out
		}
		line += bytes.Count(s[at:st.from], []byte("\n"))
		at, st.Line = st.from, line
		for i := range st.toks { // лексемы отсчитываются от начала запроса
			st.toks[i].start -= st.from
			st.toks[i].end -= st.from
		}
		out = append(out, st)
		pos = st.end
	}
}

// At выбирает запрос под курсором; курсор — в символах Unicode. Между запросами берётся предыдущий.
func At(text string, list []Stmt, cursor int) *Stmt {
	off := len(text)
	n := 0
	for i := range text {
		if n == cursor {
			off = i
			break
		}
		n++
	}
	var best *Stmt
	for i := range list {
		if best == nil || list[i].from <= off {
			best = &list[i]
		}
	}
	return best
}

func (s *Stmt) tok(i int) string {
	if i < 0 || i >= len(s.toks) {
		return ""
	}
	t := s.toks[i]
	return s.Text[t.start:t.end]
}

// word — слово в верхнем регистре; для остальных лексем — их текст.
func (s *Stmt) word(i int) string {
	if i >= 0 && i < len(s.toks) && s.toks[i].kind == tkWord {
		return strings.ToUpper(s.tok(i))
	}
	return s.tok(i)
}

// Head — первое слово запроса без открывающих скобок.
func (s *Stmt) Head() string {
	for i := range s.toks {
		if s.tok(i) != "(" {
			return s.word(i)
		}
	}
	return ""
}

// has сообщает, есть ли слово вне скобок.
func (s *Stmt) has(words ...string) bool {
	depth := 0
	for i := range s.toks {
		switch s.tok(i) {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 && s.toks[i].kind == tkWord {
			for _, w := range words {
				if s.word(i) == w {
					return true
				}
			}
		}
	}
	return false
}

// verb — что делает запрос: у WITH это команда после выражений.
func (s *Stmt) verb() string {
	h := s.Head()
	if h != "WITH" {
		return h
	}
	depth := 0
	for i := range s.toks {
		switch s.tok(i) {
		case "(":
			depth++
			continue
		case ")":
			depth--
			continue
		}
		if depth == 0 {
			switch w := s.word(i); w {
			case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "TABLE", "VALUES", "REPLACE":
				return w
			}
		}
	}
	return h
}

// Danger объясняет, чем опасен запрос; пусто — ничем.
func (s *Stmt) Danger() string {
	switch s.verb() {
	case "DELETE":
		if !s.has("WHERE") {
			return "DELETE без WHERE удалит все строки"
		}
	case "UPDATE":
		if !s.has("WHERE") {
			return "UPDATE без WHERE изменит все строки"
		}
	case "TRUNCATE":
		return "TRUNCATE удалит все строки"
	case "DROP":
		if s.word(1) == "TEMPORARY" || s.word(1) == "PREPARE" {
			return ""
		}
		return "DROP " + s.word(1) + " удалит объект без возврата"
	case "ALTER":
		if s.has("DROP") {
			return "ALTER … DROP удалит часть таблицы вместе с данными"
		}
	case "SHUTDOWN":
		return "SHUTDOWN остановит сервер баз"
	}
	return ""
}

// Params — имена вида :id вне строк и комментариев.
func (s *Stmt) Params() []string {
	var out []string
	seen := map[string]bool{}
	s.eachParam(func(name string, _, _ int) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	})
	return out
}

func (s *Stmt) eachParam(fn func(name string, start, end int)) {
	square := 0
	for i := range s.toks {
		switch s.tok(i) {
		case "[":
			square++
		case "]":
			square--
		case ":":
			if square > 0 || i+1 >= len(s.toks) { // срез массива
				continue
			}
			t, w := s.toks[i], s.toks[i+1]
			if w.kind != tkWord || w.start != t.end || isDigit(s.Text[w.start]) {
				continue
			}
			if t.start > 0 && (s.Text[t.start-1] == ':' || isWordByte(s.Text[t.start-1])) { // приведение типа, метка
				continue
			}
			fn(s.tok(i+1), t.start, w.end)
		}
	}
}

// Bind подставляет значения параметров. Число пишется числом, NULL — как NULL, остальное строкой;
// значение в одинарных кавычках — всегда строка.
func (s *Stmt) Bind(engine string, vals map[string]string) (Stmt, error) {
	var sb strings.Builder
	at := 0
	var err error
	s.eachParam(func(name string, a, b int) {
		v, ok := vals[name]
		if !ok {
			err = fmt.Errorf("не задан параметр :%s", name)
			return
		}
		sb.WriteString(s.Text[at:a])
		at = b
		switch {
		case strings.EqualFold(v, "NULL"):
			sb.WriteString("NULL")
		case numRe.MatchString(v) && engine == MySQL:
			sb.WriteString(v)
		case len(v) > 1 && v[0] == '\'' && v[len(v)-1] == '\'':
			sb.WriteString(Literal(engine, v[1:len(v)-1]))
		default:
			sb.WriteString(Literal(engine, v))
		}
	})
	if err != nil || at == 0 {
		return *s, err
	}
	sb.WriteString(s.Text[at:])
	l := Split(engine, sb.String())
	if len(l) != 1 {
		return *s, errors.New("значение параметра ломает запрос")
	}
	l[0].Line = s.Line
	return l[0], nil
}

// checkExpr проверяет, что выражение — одно и не выходит за свои скобки.
func checkExpr(engine, text string) error {
	if len(text) > 64<<10 {
		return errors.New("условие слишком длинное")
	}
	s, depth, n := []byte(text), 0, 0
	for i := 0; i < len(s); {
		t := lex(engine, s, i)
		i = t.end
		if t.open {
			return errors.New("в условии не закрыта кавычка или комментарий")
		}
		if t.kind == tkSpace || t.kind == tkComment {
			continue
		}
		n++
		switch string(s[t.start:t.end]) {
		case "(":
			depth++
		case ")":
			if depth--; depth < 0 {
				return errors.New("в условии лишняя закрывающая скобка")
			}
		case ";":
			return errors.New("в условии не должно быть точки с запятой")
		}
	}
	if depth > 0 {
		return errors.New("в условии не закрыта скобка")
	}
	if n == 0 {
		return errors.New("условие пустое")
	}
	return nil
}

func unquoteIdent(s string) string {
	if len(s) > 1 && (s[0] == '`' || s[0] == '"') {
		q := s[:1]
		return strings.ReplaceAll(s[1:len(s)-1], q+q, q)
	}
	return s
}

// source — таблица и столбцы простого запроса «SELECT столбцы FROM таблица …».
type source struct {
	ref  Ref
	cols []string // пусто: вычисляемое значение; "*": все столбцы таблицы
}

// table разбирает запрос, если он читает одну таблицу построчно: только такой результат можно править.
func (s *Stmt) table(engine string) *source {
	if s.Head() != "SELECT" || s.tok(0) == "(" || s.has("UNION", "INTERSECT", "EXCEPT", "MINUS", "GROUP", "HAVING", "DISTINCT", "INTO", "JOIN", "STRAIGHT_JOIN", "WINDOW") {
		return nil
	}
	name := func(i int) (string, bool) {
		if i >= len(s.toks) {
			return "", false
		}
		switch k := s.toks[i].kind; {
		case k == tkIdent:
			return unquoteIdent(s.tok(i)), true
		case k == tkWord:
			if engine == Postgres {
				return strings.ToLower(s.tok(i)), true
			}
			return s.tok(i), true
		}
		return "", false
	}
	// список столбцов
	var items [][]int
	cur, depth, i := []int{}, 0, 1
	for ; i < len(s.toks); i++ {
		w := s.word(i)
		if depth == 0 && w == "FROM" && s.toks[i].kind == tkWord {
			break
		}
		switch w {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 && w == "," {
			items = append(items, cur)
			cur = nil
			continue
		}
		cur = append(cur, i)
	}
	items = append(items, cur)
	if i >= len(s.toks) {
		return nil
	}
	i++
	if engine == Postgres && s.word(i) == "ONLY" {
		i++
	}
	var parts []string
	for {
		p, ok := name(i)
		if !ok {
			return nil
		}
		parts = append(parts, p)
		if i++; s.tok(i) != "." {
			break
		}
		i++
	}
	if len(parts) > 2 || s.tok(i) == "(" || s.tok(i) == "*" { // функция; таблица с потомками
		return nil
	}
	alias := parts[len(parts)-1]
	if s.word(i) == "AS" {
		i++
	}
	if i < len(s.toks) {
		switch s.word(i) {
		case "WHERE", "ORDER", "LIMIT", "OFFSET", "FETCH", "FOR", "USE", "FORCE", "IGNORE", "LOCK", "PARTITION", "TABLESAMPLE":
		default:
			a, ok := name(i)
			if !ok {
				return nil
			}
			alias = a
			i++
		}
	}
	if s.tok(i) == "," || s.tok(i) == "(" {
		return nil
	}
	out := &source{ref: Ref{Name: parts[len(parts)-1]}}
	if len(parts) == 2 {
		if engine == Postgres {
			out.ref.Schema = parts[0]
		} else {
			out.ref.DB = parts[0]
		}
	}
	for _, it := range items {
		if len(it) == 0 {
			return nil
		}
		if len(it) == 3 && s.tok(it[1]) == "." {
			if q, ok := name(it[0]); !ok || q != alias {
				return nil
			}
			it = it[2:]
		}
		if len(it) == 1 && s.tok(it[0]) == "*" {
			out.cols = append(out.cols, "*")
			continue
		}
		c := ""
		if len(it) == 1 {
			c, _ = name(it[0])
		}
		out.cols = append(out.cols, c)
	}
	return out
}
