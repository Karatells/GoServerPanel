package nginx

import (
	"path/filepath"
	"strings"
)

// dangerous собирает директивы, которыми можно выполнить код или прочитать чужие файлы.
func dangerous(nodes []*Node, confDir string, out map[string]bool) {
	for _, n := range nodes {
		name := unquote(n.Name)
		bad := name == "load_module" || name == "user" && !n.IsBlk || strings.HasPrefix(name, "perl") || strings.HasPrefix(name, "lua_") ||
			strings.HasPrefix(name, "js_") || strings.Contains(name, "_by_lua")
		if name == "include" && len(n.Args) == 1 {
			p := unquote(n.Args[0])
			if filepath.IsAbs(p) {
				bad = !strings.HasPrefix(filepath.Clean(p), filepath.Clean(confDir)+"/")
			} else {
				bad = strings.Contains(p, "..")
			}
		}
		if bad {
			out[name+" "+n.Value()] = true
		}
		if n.Block != nil {
			dangerous(n.Block, confDir, out)
		}
	}
}

// Dangerous возвращает опасные директивы, появившиеся в новом тексте по сравнению со старым.
// Неразбираемый текст не проверяется: его отклонит nginx -t.
func (m *Manager) Dangerous(old, next string) []string {
	seen, now := map[string]bool{}, map[string]bool{}
	if f, err := Parse(old); err == nil {
		dangerous(f.Nodes, m.confDir(), seen)
	}
	if f, err := Parse(next); err == nil {
		dangerous(f.Nodes, m.confDir(), now)
	}
	out := []string{}
	for k := range now {
		if !seen[k] {
			out = append(out, k)
		}
	}
	return out
}
