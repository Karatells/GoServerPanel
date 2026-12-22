package nginx

import (
	"fmt"
	"strings"
)

// Разбор конфигурации nginx без потерь: комментарии, отступы и порядок сохраняются,
// так что Print(Parse(x)) == x байт в байт.

// Node — директива или блок.
type Node struct {
	Name  string
	Args  []string // как в файле, вместе с кавычками
	IsBlk bool
	Block []*Node
	Line  int

	pre   string   // пробелы и комментарии перед именем
	seps  []string // перед каждым аргументом
	mid   string   // перед ';' или '{'
	close string   // перед '}'
}

// File — разобранный файл.
type File struct {
	Nodes []*Node
	tail  string
}

type lexer struct {
	s    string
	i    int
	line int
}

// space читает пробелы и комментарии.
func (l *lexer) space() string {
	start := l.i
	for l.i < len(l.s) {
		switch c := l.s[l.i]; {
		case c == '\n':
			l.line++
			l.i++
		case c == ' ' || c == '\t' || c == '\r':
			l.i++
		case c == '#':
			for l.i < len(l.s) && l.s[l.i] != '\n' {
				l.i++
			}
		default:
			return l.s[start:l.i]
		}
	}
	return l.s[start:l.i]
}

// word читает один аргумент: с кавычками, экранированием и ${var}.
func (l *lexer) word() (string, error) {
	start := l.i
	if c := l.s[l.i]; c == '"' || c == '\'' {
		l.i++
		for {
			if l.i >= len(l.s) {
				return "", fmt.Errorf("строка %d: не закрыта кавычка", l.line)
			}
			if l.s[l.i] == '\\' && l.i+1 < len(l.s) {
				l.i += 2
				continue
			}
			if l.s[l.i] == '\n' {
				l.line++
			}
			l.i++
			if l.s[l.i-1] == c {
				break
			}
		}
	}
	for l.i < len(l.s) {
		switch c := l.s[l.i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '}':
			return l.s[start:l.i], nil
		case c == '{':
			return l.s[start:l.i], nil
		case c == '\\' && l.i+1 < len(l.s):
			l.i += 2
		case c == '$' && l.i+1 < len(l.s) && l.s[l.i+1] == '{':
			end := strings.IndexByte(l.s[l.i:], '}')
			if end < 0 {
				return "", fmt.Errorf("строка %d: не закрыта ${…}", l.line)
			}
			l.i += end + 1
		default:
			l.i++
		}
	}
	return l.s[start:l.i], nil
}

const maxDepth = 32

func (l *lexer) block(depth int) (nodes []*Node, tail string, err error) {
	if depth > maxDepth {
		return nil, "", fmt.Errorf("строка %d: слишком глубокая вложенность", l.line)
	}
	for {
		pre := l.space()
		if l.i >= len(l.s) {
			if depth > 0 {
				return nil, "", fmt.Errorf("строка %d: скобки { } не сбалансированы — не хватает }", l.line)
			}
			return nodes, pre, nil
		}
		switch l.s[l.i] {
		case '}':
			if depth == 0 {
				return nil, "", fmt.Errorf("строка %d: скобки { } не сбалансированы — лишняя }", l.line)
			}
			l.i++
			return nodes, pre, nil
		case '{', ';':
			return nil, "", fmt.Errorf("строка %d: неожиданный символ %q", l.line, l.s[l.i])
		}
		n := &Node{pre: pre, Line: l.line}
		if n.Name, err = l.word(); err != nil {
			return nil, "", err
		}
		for {
			sp := l.space()
			if l.i >= len(l.s) || l.s[l.i] == '}' {
				return nil, "", fmt.Errorf("строка %d: после %q нет ';'", n.Line, n.Name)
			}
			if l.s[l.i] == ';' {
				l.i++
				n.mid = sp
				break
			}
			if l.s[l.i] == '{' {
				l.i++
				n.mid, n.IsBlk = sp, true
				if n.Block, n.close, err = l.block(depth + 1); err != nil {
					return nil, "", err
				}
				break
			}
			w, werr := l.word()
			if werr != nil {
				return nil, "", werr
			}
			n.seps = append(n.seps, sp)
			n.Args = append(n.Args, w)
		}
		nodes = append(nodes, n)
	}
}

// Parse разбирает текст конфигурации.
func Parse(s string) (*File, error) {
	l := &lexer{s: s, line: 1}
	nodes, tail, err := l.block(0)
	if err != nil {
		return nil, err
	}
	return &File{Nodes: nodes, tail: tail}, nil
}

func (n *Node) print(b *strings.Builder) {
	b.WriteString(n.pre)
	b.WriteString(n.Name)
	for i, a := range n.Args {
		sep := " "
		if i < len(n.seps) {
			sep = n.seps[i]
		}
		b.WriteString(sep)
		b.WriteString(a)
	}
	b.WriteString(n.mid)
	if !n.IsBlk {
		b.WriteByte(';')
		return
	}
	b.WriteByte('{')
	for _, c := range n.Block {
		c.print(b)
	}
	b.WriteString(n.close)
	b.WriteByte('}')
}

func (f *File) String() string {
	var b strings.Builder
	for _, n := range f.Nodes {
		n.print(&b)
	}
	b.WriteString(f.tail)
	return b.String()
}

// Value — аргументы через пробел.
func (n *Node) Value() string { return strings.Join(n.Args, " ") }
