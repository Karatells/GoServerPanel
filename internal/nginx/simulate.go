package nginx

// Расчёт того, какие server и location из конфига обработают запрос.

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Simulation — результат расчёта.
type Simulation struct {
	Server      string   `json:"server"`
	Location    string   `json:"location"`
	Directives  []string `json:"directives"`
	Notes       []string `json:"notes"`
	Approximate bool     `json:"approximate"`
}

func unquote(s string) string {
	if len(s) > 1 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

func matchName(pattern, host string) bool {
	pattern = unquote(pattern)
	switch {
	case strings.HasPrefix(pattern, "~"):
		re, err := regexp.Compile("(?i)" + pattern[1:])
		return err == nil && re.MatchString(host)
	case strings.HasPrefix(pattern, "*."):
		return strings.HasSuffix(host, pattern[1:])
	case strings.HasPrefix(pattern, "."):
		return host == pattern[1:] || strings.HasSuffix(host, pattern)
	case strings.HasSuffix(pattern, ".*"):
		return strings.HasPrefix(host, pattern[:len(pattern)-1])
	}
	return strings.EqualFold(pattern, host)
}

func listens(server *Node, port string) (ok, def bool) {
	found := false
	for _, n := range server.Block {
		if n.Name != "listen" || len(n.Args) == 0 {
			continue
		}
		found = true
		addr := n.Args[0]
		p := "80"
		if i := strings.LastIndexByte(addr, ':'); i >= 0 && !strings.HasSuffix(addr, "]") {
			p = addr[i+1:]
		} else if strings.Trim(addr, "0123456789") == "" {
			p = addr
		}
		if p == port {
			ok = true
			for _, a := range n.Args[1:] {
				if a == "default_server" {
					def = true
				}
			}
		}
	}
	return ok || (!found && port == "80"), def
}

func locParts(n *Node) (mod, pattern string) {
	switch len(n.Args) {
	case 1:
		a := unquote(n.Args[0])
		for _, m := range []string{"=", "~*", "~", "^~"} {
			if strings.HasPrefix(a, m) {
				return m, a[len(m):]
			}
		}
		return "", a
	case 2:
		return n.Args[0], unquote(n.Args[1])
	}
	return "", ""
}

// findLocation повторяет выбор nginx: точное совпадение, самый длинный префикс,
// затем (если префикс не ^~) первое подходящее регулярное выражение.
func findLocation(nodes []*Node, p string, approx *bool) (node *Node, final bool) {
	var best *Node
	bestLen, bestMod := -1, ""
	for _, n := range nodes {
		if n.Name != "location" || !n.IsBlk {
			continue
		}
		mod, pat := locParts(n)
		switch mod {
		case "=":
			if p == pat {
				return n, true
			}
		case "", "^~":
			if !strings.HasPrefix(pat, "@") && strings.HasPrefix(p, pat) && len(pat) > bestLen {
				best, bestLen, bestMod = n, len(pat), mod
			}
		}
	}
	if best != nil {
		inner, fin := findLocation(best.Block, p, approx)
		if fin {
			return inner, true
		}
		if inner != nil {
			best = inner
		}
	}
	if bestMod != "^~" {
		for _, n := range nodes {
			if n.Name != "location" || !n.IsBlk {
				continue
			}
			mod, pat := locParts(n)
			if mod != "~" && mod != "~*" {
				continue
			}
			if mod == "~*" {
				pat = "(?i)" + pat
			}
			re, err := regexp.Compile(pat)
			if err != nil {
				*approx = true // PCRE умеет больше, чем мы здесь проверяем
				continue
			}
			if re.MatchString(p) {
				return n, true
			}
		}
	}
	return best, false
}

func oneLine(n *Node) string {
	s := n.Name
	if len(n.Args) > 0 {
		s += " " + strings.Join(n.Args, " ")
	}
	if n.IsBlk {
		return s + " { … }"
	}
	return s + ";"
}

// Simulate разбирает конфиг одного сайта и показывает, что сделает nginx с адресом.
func Simulate(conf, rawURL string) (Simulation, error) {
	res := Simulation{Directives: []string{}, Notes: []string{}}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return res, fmt.Errorf("введите полный адрес: http://домен/путь")
	}
	f, err := Parse(conf)
	if err != nil {
		return res, err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	host := strings.ToLower(u.Hostname())
	var chosen, byDefault, first *Node
	for _, n := range f.Nodes {
		if n.Name != "server" || !n.IsBlk {
			continue
		}
		ok, def := listens(n, port)
		if !ok {
			continue
		}
		if first == nil {
			first = n
		}
		if def {
			byDefault = n
		}
		for _, d := range n.Block {
			if d.Name == "server_name" {
				for _, a := range d.Args {
					if chosen == nil && matchName(a, host) {
						chosen = n
					}
				}
			}
		}
	}
	if chosen == nil {
		if chosen = byDefault; chosen == nil {
			chosen = first
		}
		if chosen == nil {
			res.Notes = append(res.Notes, "в этом конфиге ничего не слушает порт "+port)
			return res, nil
		}
		res.Notes = append(res.Notes, "ни один server_name не подходит: этот конфиг получит запрос, только если у nginx нет более подходящего сайта")
	}
	res.Server = "server"
	for _, d := range chosen.Block {
		switch d.Name {
		case "listen", "server_name":
			res.Server += " · " + strings.TrimSuffix(oneLine(d), ";")
		case "return", "rewrite", "allow", "deny", "auth_basic", "auth_request", "if", "limit_req":
			res.Directives = append(res.Directives, "server: "+oneLine(d))
			if d.Name == "return" {
				res.Notes = append(res.Notes, "server отвечает сразу (return), location не выбирается")
				return res, nil
			}
			if d.Name == "if" || d.Name == "rewrite" {
				res.Approximate = true
			}
		}
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	loc, _ := findLocation(chosen.Block, clean, &res.Approximate)
	if loc == nil {
		res.Notes = append(res.Notes, "ни один location не подходит: действуют директивы server")
		return res, nil
	}
	res.Location = strings.TrimSuffix(oneLine(loc), " { … }")
	for _, d := range loc.Block {
		res.Directives = append(res.Directives, oneLine(d))
		if d.Name == "rewrite" || d.Name == "if" || (d.Name == "try_files" && len(d.Args) > 0 && strings.HasPrefix(d.Args[len(d.Args)-1], "/")) {
			res.Approximate = true
		}
	}
	if res.Approximate {
		res.Notes = append(res.Notes, "расчёт приближённый: есть внутренние перенаправления или условия")
	}
	return res, nil
}
