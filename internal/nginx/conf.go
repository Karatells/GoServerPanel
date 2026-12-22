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

// WriteConf сохраняет файл. checkOnly — только проверить, не меняя боевые файлы.
func (m *Manager) WriteConf(ctx context.Context, name, content string, checkOnly bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeConf(ctx, name, content, checkOnly)
}

// EditConf читает файл, меняет его функцией edit и сохраняет — всё в одной очереди,
// чтобы параллельное сохранение не потерялось.
func (m *Manager) EditConf(ctx context.Context, name string, edit func(string) (string, error), checkOnly bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.ReadConf(name, false)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	content, err := edit(old)
	if err != nil {
		return "", err
	}
	return m.writeConf(ctx, name, content, checkOnly)
}

func (m *Manager) writeConf(ctx context.Context, name, content string, checkOnly bool) (string, error) {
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
	if _, err := Parse(content); err != nil {
		return "", err
	}
	old, oldErr := os.ReadFile(p)
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	out, err := m.commit(ctx, []change{{path: p, data: []byte(content), mode: mode}}, checkOnly)
	if err != nil {
		return out, err
	}
	if !checkOnly && oldErr == nil && string(old) != content {
		_ = atomicWrite(p+".gsp-bak", old, 0o600)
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
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if _, err := m.commit(ctx, []change{{path: p, delete: true}}, false); err != nil {
		return fmt.Errorf("файл не удалён: %w", err)
	}
	_ = atomicWrite(p+".gsp-bak", old, 0o600)
	return nil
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

// blockOf возвращает список директив контекста ("" — главный) и сам блок.
func blockOf(f *File, block string) (*[]*Node, *Node) {
	if block == "" {
		return &f.Nodes, nil
	}
	for _, n := range f.Nodes {
		if n.IsBlk && n.Name == block {
			return &n.Block, n
		}
	}
	return nil, nil
}

// ReadSettings возвращает значения известных директив (пусто — не задано).
func ReadSettings(conf string) map[string]string {
	out := map[string]string{}
	for _, t := range Tunables {
		out[t.Key] = ""
	}
	f, err := Parse(conf)
	if err != nil {
		return out
	}
	for _, t := range Tunables {
		if list, _ := blockOf(f, t.Block); list != nil {
			for _, n := range *list {
				if !n.IsBlk && n.Name == t.Key {
					out[t.Key] = n.Value()
				}
			}
		}
	}
	return out
}

// ApplySettings меняет, добавляет или удаляет (пустое значение) известные директивы.
func ApplySettings(conf string, vals map[string]string) (string, error) {
	f, err := Parse(conf)
	if err != nil {
		return "", fmt.Errorf("nginx.conf не разбирается: %w", err)
	}
	for _, t := range Tunables {
		v, ok := vals[t.Key]
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v != "" && !t.Re.MatchString(v) {
			return "", fmt.Errorf("недопустимое значение %s: %q", t.Key, v)
		}
		if err := setDirective(f, t.Block, t.Key, v); err != nil {
			return "", err
		}
	}
	return f.String(), nil
}

// keptComments — комментарии из отступа удаляемой директивы, чтобы они не пропали.
func keptComments(pre string) string {
	if !strings.Contains(pre, "#") {
		return ""
	}
	return strings.TrimRight(pre, " \t\r\n")
}

func setDirective(f *File, block, key, val string) error {
	list, owner := blockOf(f, block)
	if list == nil {
		if val == "" {
			return nil
		}
		return fmt.Errorf("в nginx.conf нет блока %s { }", block)
	}
	found, carry := false, ""
	out := make([]*Node, 0, len(*list)+1)
	for _, n := range *list {
		if !n.IsBlk && n.Name == key {
			if found || val == "" {
				carry += keptComments(n.pre)
				continue // дубль или удаление
			}
			found = true
			n.Args, n.seps, n.mid = []string{val}, []string{" "}, ""
		}
		if carry != "" {
			n.pre, carry = carry+n.pre, ""
		}
		out = append(out, n)
	}
	if carry != "" {
		if owner != nil {
			owner.close = carry + owner.close
		} else {
			f.tail = carry + f.tail
		}
	}
	*list = out
	if found || val == "" {
		return nil
	}
	nn := &Node{Name: key, Args: []string{val}, seps: []string{" "}}
	if owner == nil {
		// главный контекст: перед первым блоком (events, http)
		at := len(out)
		for i, n := range out {
			if n.IsBlk {
				at = i
				break
			}
		}
		if at == len(out) {
			nn.pre = "\n"
		} else {
			// комментарии и пустые строки остаются перед новой директивой
			nn.pre, out[at].pre = out[at].pre, "\n\n"
			if nn.pre == "" {
				out[at].pre = "\n"
			}
		}
		*list = append(out[:at], append([]*Node{nn}, out[at:]...)...)
		return nil
	}
	indent := "    "
	if len(out) > 0 {
		if i := strings.LastIndexByte(out[0].pre, '\n'); i >= 0 && out[0].pre[i+1:] != "" {
			indent = out[0].pre[i+1:]
		}
	}
	nn.pre = "\n" + indent
	*list = append([]*Node{nn}, out...)
	return nil
}
