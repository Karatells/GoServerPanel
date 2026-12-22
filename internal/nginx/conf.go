package nginx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Редактирование общих файлов nginx: nginx.conf, conf.d/*.conf, snippets/*.
// Каждое сохранение проверяется через nginx -t и откатывается при ошибке.

const maxConfSize = 1 << 20

var confNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type ConfFile struct {
	Name      string `json:"name"`
	Group     string `json:"group"` // main | conf.d | snippets
	Size      int64  `json:"size"`
	HasBackup bool   `json:"has_backup"`
}

func (m *Manager) confDir() string {
	if m.Cfg.NginxConfDir != "" {
		return m.Cfg.NginxConfDir
	}
	return "/etc/nginx"
}

// confPathOf превращает имя из API в путь; допускаются только известные места.
func (m *Manager) confPathOf(name string) (path, group string, err error) {
	switch {
	case name == "nginx.conf":
		return filepath.Join(m.confDir(), name), "main", nil
	case strings.HasPrefix(name, "conf.d/"):
		base := strings.TrimPrefix(name, "conf.d/")
		if !confNameRe.MatchString(base) || !strings.HasSuffix(base, ".conf") {
			return "", "", fmt.Errorf("имя файла в conf.d: латиница, цифры, . _ - и окончание .conf")
		}
		return filepath.Join(m.confDir(), "conf.d", base), "conf.d", nil
	case strings.HasPrefix(name, "snippets/"):
		base := strings.TrimPrefix(name, "snippets/")
		if !confNameRe.MatchString(base) {
			return "", "", fmt.Errorf("недопустимое имя файла")
		}
		return filepath.Join(m.confDir(), "snippets", base), "snippets", nil
	}
	return "", "", fmt.Errorf("редактировать можно nginx.conf, conf.d/* и snippets/*")
}

func (m *Manager) ListConf() []ConfFile {
	out := []ConfFile{}
	add := func(name string) {
		p, g, err := m.confPathOf(name)
		if err != nil {
			return
		}
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			return
		}
		_, berr := os.Stat(p + ".gsp-bak")
		out = append(out, ConfFile{Name: name, Group: g, Size: st.Size(), HasBackup: berr == nil})
	}
	add("nginx.conf")
	for _, dir := range []string{"conf.d", "snippets"} {
		ents, _ := os.ReadDir(filepath.Join(m.confDir(), dir))
		names := []string{}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".gsp-bak") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			add(dir + "/" + n)
		}
	}
	return out
}

func (m *Manager) ReadConf(name string, backup bool) (string, error) {
	p, _, err := m.confPathOf(name)
	if err != nil {
		return "", err
	}
	if backup {
		p += ".gsp-bak"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) && backup {
			return "", fmt.Errorf("предыдущей версии нет")
		}
		return "", err
	}
	return string(b), nil
}

// WriteConf сохраняет файл. checkOnly — только проверить nginx -t и вернуть всё как было.
func (m *Manager) WriteConf(ctx context.Context, name, content string, checkOnly bool) (string, error) {
	p, _, err := m.confPathOf(name)
	if err != nil {
		return "", err
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if len(content) > maxConfSize || strings.ContainsRune(content, 0) {
		return "", fmt.Errorf("файл слишком большой или содержит недопустимые символы")
	}
	if name != "nginx.conf" && strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("пустой файл не сохраняется — удалите его")
	}
	if depth, ok := braceDepth(content); !ok || depth != 0 {
		return "", fmt.Errorf("скобки { } не сбалансированы")
	}
	old, oldErr := os.ReadFile(p)
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := atomicWrite(p, []byte(content), mode); err != nil {
		return "", err
	}
	restore := func() {
		if oldErr == nil {
			_ = atomicWrite(p, old, mode)
		} else {
			_ = os.Remove(p)
		}
	}
	out, terr := m.Test(ctx)
	if terr != nil {
		restore()
		return out, fmt.Errorf("nginx -t: %s", out)
	}
	if checkOnly {
		restore()
		return out, nil
	}
	if oldErr == nil && string(old) != content {
		_ = atomicWrite(p+".gsp-bak", old, 0o600)
	}
	if rerr := m.Reload(ctx); rerr != nil {
		return out, fmt.Errorf("файл сохранён, но перезагрузка nginx не удалась: %w", rerr)
	}
	return out, nil
}

func (m *Manager) DeleteConf(ctx context.Context, name string) error {
	p, g, err := m.confPathOf(name)
	if err != nil {
		return err
	}
	if g == "main" {
		return fmt.Errorf("nginx.conf удалить нельзя")
	}
	old, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	_ = atomicWrite(p+".gsp-bak", old, 0o600)
	if err := os.Remove(p); err != nil {
		return err
	}
	if out, terr := m.Test(ctx); terr != nil {
		_ = atomicWrite(p, old, mode)
		return fmt.Errorf("без этого файла nginx не запустится: %s", out)
	}
	return m.Reload(ctx)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gsp-tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	_ = os.Chmod(name, mode)
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// braceDepth считает баланс { } вне комментариев и строк. ok=false — отрицательный баланс.
func braceDepth(s string) (depth int, ok bool) {
	for _, line := range strings.Split(s, "\n") {
		var q byte
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case q != 0:
				if c == '\\' {
					i++
				} else if c == q {
					q = 0
				}
			case c == '#':
				i = len(line)
			case c == '"' || c == '\'':
				q = c
			case c == '{':
				depth++
			case c == '}':
				depth--
				if depth < 0 {
					return depth, false
				}
			}
		}
	}
	return depth, true
}

// ---------- настройки основного конфига ----------

type Tunable struct {
	Key   string
	Block string // "" — главный контекст, иначе events/http
	Re    *regexp.Regexp
}

var Tunables = []Tunable{
	{"worker_processes", "", regexp.MustCompile(`^(auto|\d{1,3})$`)},
	{"worker_rlimit_nofile", "", regexp.MustCompile(`^\d{3,7}$`)},
	{"worker_connections", "events", regexp.MustCompile(`^\d{2,6}$`)},
	{"keepalive_timeout", "http", regexp.MustCompile(`^\d{1,5}[smh]?$`)},
	{"client_max_body_size", "http", regexp.MustCompile(`^\d{1,5}[kKmMgG]?$`)},
	{"server_tokens", "http", regexp.MustCompile(`^(on|off)$`)},
	{"gzip", "http", regexp.MustCompile(`^(on|off)$`)},
	{"gzip_comp_level", "http", regexp.MustCompile(`^[1-9]$`)},
}

// scanDirectives находит директивы и блоки; возвращает для каждой строки текущий контекст.
func scanDirectives(lines []string) (ctxs []string, opens map[string]int) {
	ctxs = make([]string, len(lines))
	opens = map[string]int{}
	var stack []string
	for i, line := range lines {
		cur := ""
		if len(stack) > 0 {
			cur = stack[len(stack)-1]
		}
		ctxs[i] = cur
		code := line
		if j := strings.Index(code, "#"); j >= 0 {
			code = code[:j]
		}
		t := strings.TrimSpace(code)
		if strings.HasSuffix(t, "{") && len(stack) <= 1 {
			f := strings.Fields(strings.TrimSuffix(t, "{"))
			if len(f) > 0 {
				if _, ok := opens[f[0]]; !ok && len(stack) == 0 {
					opens[f[0]] = i
				}
				stack = append(stack, f[0])
				continue
			}
		}
		if strings.HasSuffix(t, "{") {
			stack = append(stack, "?")
		}
		for n := strings.Count(t, "}"); n > 0 && len(stack) > 0; n-- {
			stack = stack[:len(stack)-1]
		}
	}
	return
}

func firstWord(line string) (word, rest string) {
	if j := strings.Index(line, "#"); j >= 0 {
		line = line[:j]
	}
	t := strings.TrimSpace(line)
	if t == "" || strings.HasSuffix(t, "{") || strings.HasPrefix(t, "}") {
		return "", ""
	}
	t = strings.TrimSuffix(t, ";")
	f := strings.Fields(t)
	if len(f) == 0 {
		return "", ""
	}
	return f[0], strings.Join(f[1:], " ")
}

// ReadSettings возвращает значения известных директив (пусто — не задано).
func ReadSettings(conf string) map[string]string {
	lines := strings.Split(conf, "\n")
	ctxs, _ := scanDirectives(lines)
	out := map[string]string{}
	for _, t := range Tunables {
		out[t.Key] = ""
	}
	for i, l := range lines {
		w, v := firstWord(l)
		for _, t := range Tunables {
			if w == t.Key && ctxs[i] == t.Block {
				out[t.Key] = v
			}
		}
	}
	return out
}

// ApplySettings меняет, добавляет или удаляет (пустое значение) известные директивы.
func ApplySettings(conf string, vals map[string]string) (string, error) {
	for _, t := range Tunables {
		v, ok := vals[t.Key]
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v != "" && !t.Re.MatchString(v) {
			return "", fmt.Errorf("недопустимое значение %s: %q", t.Key, v)
		}
		var err error
		if conf, err = setDirective(conf, t.Block, t.Key, v); err != nil {
			return "", err
		}
	}
	return conf, nil
}

func setDirective(conf, block, key, val string) (string, error) {
	lines := strings.Split(conf, "\n")
	ctxs, opens := scanDirectives(lines)
	found := false
	out := make([]string, 0, len(lines)+1)
	for i, l := range lines {
		if w, _ := firstWord(l); w == key && ctxs[i] == block {
			if found || val == "" {
				continue // дубль или удаление
			}
			found = true
			indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
			out = append(out, indent+key+" "+val+";")
			continue
		}
		out = append(out, l)
	}
	if found || val == "" {
		return strings.Join(out, "\n"), nil
	}
	lines = out
	if block == "" {
		_, opens = scanDirectives(lines) // строки могли сдвинуться при удалении дублей
		at := len(lines)
		for _, b := range []string{"events", "http"} {
			if i, ok := opens[b]; ok && i < at {
				at = i
			}
		}
		ins := key + " " + val + ";"
		lines = append(lines[:at], append([]string{ins}, lines[at:]...)...)
		return strings.Join(lines, "\n"), nil
	}
	i, ok := opens[block]
	if !ok {
		return "", fmt.Errorf("в nginx.conf нет блока %s { }", block)
	}
	indent := "    "
	if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "\t") {
		indent = "\t"
	}
	ins := indent + key + " " + val + ";"
	lines = append(lines[:i+1], append([]string{ins}, lines[i+1:]...)...)
	return strings.Join(lines, "\n"), nil
}
