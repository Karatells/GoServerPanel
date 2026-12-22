package nginx

// Общие объекты nginx: панель держит их в своих файлах и не трогает остальную конфигурацию.

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"goserverpanel/internal/store"
)

var (
	objNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	zoneSizeRe = regexp.MustCompile(`^[1-9]\d{0,4}[kmg]$`)
	rateRe     = regexp.MustCompile(`^[1-9]\d{0,5}r/[sm]$`)
	durRe      = regexp.MustCompile(`^[1-9]\d{0,5}[smhd]$`)
	varRe      = regexp.MustCompile(`^\$[a-z][a-z0-9_]{0,60}$`)
	logVarRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,60}$`)
	hostAddrRe = regexp.MustCompile(`^([A-Za-z0-9._-]+|\[[0-9A-Fa-f:]+\]):\d{1,5}$|^unix:/[A-Za-z0-9._/-]+$`)
)

// quotable: строка безопасно помещается в двойные кавычки конфига.
func quotable(s string, max int) bool {
	return len(s) <= max && !strings.ContainsAny(s, "\"\r\n\x00") && (len(s)-len(strings.TrimRight(s, `\`)))%2 == 0
}

func upstreamServers(list []string) ([]string, error) {
	out := []string{}
	for _, raw := range cleanList(list) {
		f := strings.Fields(raw)
		if !hostAddrRe.MatchString(f[0]) {
			return nil, fmt.Errorf("адрес сервера вида host:port, получено %q", f[0])
		}
		for _, p := range f[1:] {
			if !upParamRe.MatchString(p) {
				return nil, fmt.Errorf("неизвестный параметр сервера %q", p)
			}
		}
		out = append(out, strings.Join(f, " "))
	}
	if len(out) == 0 || len(out) > 32 {
		return nil, fmt.Errorf("нужен от 1 до 32 серверов")
	}
	return out, nil
}

// ValidateGlobal проверяет и нормализует общие объекты.
func ValidateGlobal(g *store.NginxGlobal) error {
	names := map[string]bool{}
	unique := func(kind, name string) error {
		if !objNameRe.MatchString(name) {
			return fmt.Errorf("%s: имя из латинских букв, цифр и _, начинается с буквы (получено %q)", kind, name)
		}
		if names[kind+" "+name] {
			return fmt.Errorf("%s %q задан дважды", kind, name)
		}
		names[kind+" "+name] = true
		return nil
	}
	if len(g.Upstreams)+len(g.Zones)+len(g.Caches)+len(g.Maps)+len(g.LogFormats)+len(g.Streams) > 200 {
		return fmt.Errorf("слишком много объектов")
	}
	for i := range g.Upstreams {
		u := &g.Upstreams[i]
		if err := unique("upstream", u.Name); err != nil {
			return err
		}
		var err error
		if u.Servers, err = upstreamServers(u.Servers); err != nil {
			return fmt.Errorf("upstream %s: %w", u.Name, err)
		}
		switch u.Balance {
		case "", "round_robin", "least_conn", "ip_hash", "random":
		default:
			return fmt.Errorf("upstream %s: неизвестный алгоритм", u.Name)
		}
		if u.Keepalive < 0 || u.Keepalive > 1024 {
			return fmt.Errorf("upstream %s: keepalive 0–1024", u.Name)
		}
	}
	for i := range g.Zones {
		z := &g.Zones[i]
		if err := unique("зона", z.Name); err != nil {
			return err
		}
		if z.Key == "" {
			z.Key = "$binary_remote_addr"
		}
		if z.Size == "" {
			z.Size = "10m"
		}
		if !varRe.MatchString(z.Key) || !zoneSizeRe.MatchString(z.Size) {
			return fmt.Errorf("зона %s: ключ — переменная nginx, размер вида 10m", z.Name)
		}
		if z.Kind != "req" && z.Kind != "conn" {
			return fmt.Errorf("зона %s: тип req или conn", z.Name)
		}
		if z.Kind == "req" && !rateRe.MatchString(z.Rate) {
			return fmt.Errorf("зона %s: скорость вида 10r/s или 30r/m", z.Name)
		}
	}
	for i := range g.Caches {
		c := &g.Caches[i]
		if err := unique("кэш", c.Name); err != nil {
			return err
		}
		if c.Keys == "" {
			c.Keys = "10m"
		}
		if c.MaxSize == "" {
			c.MaxSize = "512m"
		}
		if c.Inactive == "" {
			c.Inactive = "60m"
		}
		if (c.Kind != "fastcgi" && c.Kind != "proxy") || !zoneSizeRe.MatchString(c.Keys) || !zoneSizeRe.MatchString(c.MaxSize) || !durRe.MatchString(c.Inactive) {
			return fmt.Errorf("кэш %s: тип fastcgi или proxy, размеры вида 10m/1g, срок вида 60m", c.Name)
		}
	}
	for i := range g.Maps {
		m := &g.Maps[i]
		if err := unique("переменная", m.Name); err != nil {
			return err
		}
		if !m.Geo && !varRe.MatchString(m.Source) {
			return fmt.Errorf("map %s: источник — переменная вида $host", m.Name)
		}
		if m.Geo && m.Source != "" && !varRe.MatchString(m.Source) {
			return fmt.Errorf("geo %s: источник — переменная вида $remote_addr", m.Name)
		}
		if !quotable(m.Default, 500) || len(m.Entries) > 1000 {
			return fmt.Errorf("map %s: недопустимое значение по умолчанию или слишком много строк", m.Name)
		}
		for _, e := range m.Entries {
			if !quotable(e.To, 500) || e.From == "" || (m.Geo && !validNet(e.From)) || (!m.Geo && !quotable(e.From, 500)) {
				return fmt.Errorf("map %s: недопустимая строка %q → %q", m.Name, e.From, e.To)
			}
			switch e.From {
			case "default", "include", "hostnames", "volatile":
				return fmt.Errorf("map %s: %q — служебное слово", m.Name, e.From)
			}
		}
	}
	for i := range g.LogFormats {
		l := &g.LogFormats[i]
		if err := unique("формат", l.Name); err != nil {
			return err
		}
		if l.Name == "combined" {
			return fmt.Errorf("имя combined занято nginx")
		}
		l.Fields = cleanList(l.Fields)
		for j := range l.Fields {
			l.Fields[j] = strings.TrimPrefix(l.Fields[j], "$")
			if !logVarRe.MatchString(l.Fields[j]) {
				return fmt.Errorf("формат %s: %q не похоже на переменную", l.Name, l.Fields[j])
			}
		}
		if len(l.Fields) == 0 || len(l.Fields) > 60 {
			return fmt.Errorf("формат %s: укажите от 1 до 60 переменных", l.Name)
		}
	}
	r := &g.RealIP
	r.From = cleanList(r.From)
	for _, a := range r.From {
		if !validNet(a) {
			return fmt.Errorf("реальный IP: %q не похоже на адрес или сеть", a)
		}
	}
	if len(r.From) > 0 && r.Header == "" {
		r.Header = "X-Forwarded-For"
	}
	if r.Header != "" && r.Header != "proxy_protocol" && !hdrNameRe.MatchString(r.Header) {
		return fmt.Errorf("реальный IP: некорректный заголовок")
	}
	switch g.CatchAll.Action {
	case "", "444", "404":
	default:
		return fmt.Errorf("ответ на неизвестный домен: 444 или 404")
	}
	ports := map[string]bool{}
	for i := range g.Streams {
		s := &g.Streams[i]
		if err := unique("stream", s.Name); err != nil {
			return err
		}
		if s.Listen < 1 || s.Listen > 65535 || s.Listen == 22 || s.Listen == 80 || s.Listen == 443 {
			return fmt.Errorf("stream %s: порт 1–65535, кроме 22, 80 и 443", s.Name)
		}
		key := fmt.Sprint(s.Listen, s.UDP)
		if ports[key] {
			return fmt.Errorf("stream %s: порт %d уже занят другим пробросом", s.Name, s.Listen)
		}
		ports[key] = true
		var err error
		if s.Servers, err = upstreamServers(s.Servers); err != nil {
			return fmt.Errorf("stream %s: %w", s.Name, err)
		}
		if s.Timeout != "" && !durRe.MatchString(s.Timeout) {
			return fmt.Errorf("stream %s: таймаут вида 10m", s.Name)
		}
		s.Allow = cleanList(s.Allow)
		for _, a := range s.Allow {
			if !validNet(a) {
				return fmt.Errorf("stream %s: %q не похоже на адрес или сеть", s.Name, a)
			}
		}
	}
	return nil
}

const header = "# Managed by GoServerPanel (общие объекты). Ручные правки будут перезаписаны.\n"

func renderGlobal(g store.NginxGlobal, cacheDir string) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	for _, u := range g.Upstreams {
		p("upstream %s {", u.Name)
		if u.Balance != "" && u.Balance != "round_robin" {
			p("    %s;", u.Balance)
		}
		for _, s := range u.Servers {
			p("    server %s;", s)
		}
		if u.Keepalive > 0 {
			p("    keepalive %d;", u.Keepalive)
		}
		p("}")
	}
	for _, z := range g.Zones {
		if z.Kind == "req" {
			p("limit_req_zone %s zone=%s:%s rate=%s;", z.Key, z.Name, z.Size, z.Rate)
		} else {
			p("limit_conn_zone %s zone=%s:%s;", z.Key, z.Name, z.Size)
		}
	}
	for _, c := range g.Caches {
		p("%s_cache_path %s levels=1:2 keys_zone=%s:%s max_size=%s inactive=%s use_temp_path=off;", c.Kind, filepath.Join(cacheDir, c.Name), c.Name, c.Keys, c.MaxSize, c.Inactive)
	}
	for _, m := range g.Maps {
		kind, src := "map", m.Source+" "
		if m.Geo {
			kind = "geo"
			if m.Source == "" {
				src = ""
			}
		}
		p("%s %s$%s {", kind, src, m.Name)
		p(`    default "%s";`, m.Default)
		for _, e := range m.Entries {
			if m.Geo {
				p(`    %s "%s";`, e.From, e.To)
			} else {
				p(`    "%s" "%s";`, e.From, e.To)
			}
		}
		p("}")
	}
	for _, l := range g.LogFormats {
		parts := []string{}
		for _, f := range l.Fields {
			if l.JSON {
				parts = append(parts, `"`+f+`":"$`+f+`"`)
			} else {
				parts = append(parts, "$"+f)
			}
		}
		if l.JSON {
			p("log_format %s escape=json '{%s}';", l.Name, strings.Join(parts, ","))
		} else {
			p("log_format %s '%s';", l.Name, strings.Join(parts, " "))
		}
	}
	if len(g.RealIP.From) > 0 {
		for _, a := range g.RealIP.From {
			p("set_real_ip_from %s;", a)
		}
		p("real_ip_header %s;", g.RealIP.Header)
		if g.RealIP.Recursive {
			p("real_ip_recursive on;")
		}
	}
	if g.CatchAll.Action != "" {
		p("server {")
		p("    listen 80 default_server;")
		p("    server_name _;")
		p("    return %s;", g.CatchAll.Action)
		p("}")
	}
	if g.Status {
		p("server {")
		p("    listen %s;", StatusAddr)
		p("    access_log off;")
		p("    location = /gsp_status {")
		p("        stub_status;")
		p("        allow 127.0.0.1;")
		p("        deny all;")
		p("    }")
		p("}")
	}
	if b.Len() == 0 {
		return ""
	}
	return header + b.String()
}

func renderStream(g store.NginxGlobal) string {
	if len(g.Streams) == 0 {
		return ""
	}
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("stream {")
	for _, s := range g.Streams {
		p("    upstream gsp_stream_%s {", s.Name)
		for _, srv := range s.Servers {
			p("        server %s;", srv)
		}
		p("    }")
		udp := ""
		if s.UDP {
			udp = " udp"
		}
		p("    server {")
		p("        listen %s%s;", strconv.Itoa(s.Listen), udp)
		if len(s.Allow) > 0 {
			for _, a := range s.Allow {
				p("        allow %s;", a)
			}
			p("        deny all;")
		}
		p("        proxy_pass gsp_stream_%s;", s.Name)
		if s.Timeout != "" {
			p("        proxy_timeout %s;", s.Timeout)
		}
		p("    }")
	}
	p("}")
	return header + b.String()
}

// CacheRoot — каталог кэшей панели.
func (m *Manager) CacheRoot() string {
	if m.CacheDir != "" {
		return m.CacheDir
	}
	return "/var/cache/nginx/gsp"
}

// withStreamInclude добавляет или убирает include файла stream в nginx.conf.
func withStreamInclude(conf, path string, want bool) (string, error) {
	f, err := Parse(conf)
	if err != nil {
		return "", fmt.Errorf("nginx.conf не разбирается: %w", err)
	}
	at := -1
	for i, n := range f.Nodes {
		if n.Name == "include" && len(n.Args) == 1 && unquote(n.Args[0]) == path {
			at = i
		}
	}
	switch {
	case want && at < 0:
		f.Nodes = append(f.Nodes, &Node{Name: "include", Args: []string{path}, seps: []string{" "}, pre: "\n\n"})
	case !want && at >= 0:
		carry := keptComments(f.Nodes[at].pre)
		f.Nodes = append(f.Nodes[:at], f.Nodes[at+1:]...)
		f.tail = carry + f.tail
	default:
		return conf, nil
	}
	return f.String(), nil
}

// ApplyGlobal записывает общие объекты одним изменением.
func (m *Manager) ApplyGlobal(ctx context.Context, g store.NginxGlobal, checkOnly bool) error {
	httpFile := filepath.Join(m.confDir(), "conf.d", "gsp-global.conf")
	streamFile := filepath.Join(m.confDir(), "gsp-stream.conf")
	mainFile := filepath.Join(m.confDir(), "nginx.conf")
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(g.Caches) > 0 && !checkOnly {
		if err := os.MkdirAll(m.CacheRoot(), 0o755); err != nil {
			return err
		}
	}
	var changes []change
	put := func(path, content string) {
		old, err := os.ReadFile(path)
		switch {
		case content == "" && err == nil:
			changes = append(changes, change{path: path, delete: true})
		case content != "" && string(old) != content:
			changes = append(changes, change{path: path, data: []byte(content), mode: 0o644})
		}
	}
	put(httpFile, renderGlobal(g, m.CacheRoot()))
	stream := renderStream(g)
	put(streamFile, stream)
	if main, err := os.ReadFile(mainFile); err == nil {
		next, err := withStreamInclude(string(main), streamFile, stream != "")
		if err != nil {
			return err
		}
		if next != string(main) {
			changes = append(changes, change{path: mainFile, data: []byte(next), mode: 0o644})
		}
	}
	if g.CatchAll.Action != "" && g.CatchAll.DisableDefault {
		if p := filepath.Join(m.Cfg.NginxEnabled, "default"); m.Cfg.NginxEnabled != "" {
			if _, err := os.Lstat(p); err == nil {
				changes = append(changes, change{path: p, delete: true})
			}
		}
	}
	if len(changes) == 0 {
		return nil
	}
	_, err := m.commit(ctx, changes, checkOnly)
	if err != nil && strings.Contains(err.Error(), `unknown directive "stream"`) {
		return fmt.Errorf("модуль stream не подключён: установите пакет libnginx-mod-stream. %w", err)
	}
	return err
}

// CacheUsage — сколько места занимает кэш.
func (m *Manager) CacheUsage(name string) (files int, size int64) {
	if !objNameRe.MatchString(name) {
		return 0, 0
	}
	_ = filepath.WalkDir(filepath.Join(m.CacheRoot(), name), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if st, err := d.Info(); err == nil {
				files, size = files+1, size+st.Size()
			}
		}
		return nil
	})
	return
}

// PurgeCache удаляет содержимое кэша.
func (m *Manager) PurgeCache(name string) error {
	if !objNameRe.MatchString(name) {
		return fmt.Errorf("некорректное имя кэша")
	}
	dir := filepath.Join(m.CacheRoot(), name)
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
