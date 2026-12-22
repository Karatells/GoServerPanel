package nginx

// Сайты, созданные не панелью: только чтение.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Foreign — конфиг с блоками server, которым панель не управляет.
type Foreign struct {
	Path    string   `json:"path"`
	Enabled bool     `json:"enabled"`
	Names   []string `json:"names"`
	Listen  []string `json:"listen"`
	Roots   []string `json:"roots"`
	Proxies []string `json:"proxies"`
	PHP     []string `json:"php"`
	TLS     bool     `json:"tls"`
	Error   string   `json:"error,omitempty"`
	Content string   `json:"content"`
}

func addUnique(list *[]string, v string) {
	for _, x := range *list {
		if x == v {
			return
		}
	}
	*list = append(*list, v)
}

func (f *Foreign) collect(nodes []*Node, inServer bool) (servers int) {
	for _, n := range nodes {
		v := strings.Join(n.Args, " ")
		if n.Name == "server" && n.IsBlk {
			servers++
			f.collect(n.Block, true)
			continue
		}
		if inServer {
			switch n.Name {
			case "server_name":
				for _, a := range n.Args {
					addUnique(&f.Names, unquote(a))
				}
			case "listen":
				addUnique(&f.Listen, v)
				for _, a := range n.Args {
					f.TLS = f.TLS || a == "ssl" || a == "quic"
				}
			case "root", "alias":
				addUnique(&f.Roots, v)
			case "proxy_pass":
				addUnique(&f.Proxies, v)
			case "fastcgi_pass":
				addUnique(&f.PHP, v)
			}
		}
		servers += f.collect(n.Block, inServer)
	}
	return servers
}

// ForeignSites перечисляет конфиги сайтов, созданные не панелью.
func (m *Manager) ForeignSites() []Foreign {
	enabled := map[string]bool{}
	paths := []string{}
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	seen := map[string]bool{}
	add := func(dir, pattern string, on bool) {
		files, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, p := range files {
			base := filepath.Base(p)
			if strings.HasPrefix(base, "gsp-") || strings.HasPrefix(base, ".") || strings.HasSuffix(base, ".gsp-bak") {
				continue
			}
			real := resolve(p)
			if on {
				enabled[real] = true
			}
			if !seen[real] {
				seen[real] = true
				paths = append(paths, real)
			}
		}
	}
	add(m.Cfg.NginxEnabled, "*", true)
	add(filepath.Join(m.confDir(), "conf.d"), "*.conf", true)
	add(m.Cfg.NginxAvailable, "*", false)
	out := []Foreign{}
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > maxConfSize {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil || strings.Contains(string(b), "PRIVATE KEY") || strings.HasPrefix(string(b), "# Managed by GoServerPanel") {
			continue
		}
		f := Foreign{Path: p, Enabled: enabled[p], Names: []string{}, Listen: []string{}, Roots: []string{}, Proxies: []string{}, PHP: []string{}, Content: string(b)}
		tree, err := Parse(string(b))
		if err != nil {
			f.Error = err.Error()
		} else if f.collect(tree.Nodes, false) == 0 {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
