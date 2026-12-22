package nginx

// Дополнительные настройки домена: проверка, хеши паролей и куски генерируемого конфига.

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"goserverpanel/internal/store"
)

var (
	authUserRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	hdrNameRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	originRe   = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:\d{1,5})?$`)
	fileNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	siteIDRe   = regexp.MustCompile(`^[0-9a-f]{1,32}$`)
	cookieRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	phpSizeRe  = regexp.MustCompile(`^[1-9]\d{0,5}[KMG]$`)
)

// SSHA — формат пароля, который nginx проверяет сам (без зависимости от crypt системы).
func SSHA(password string) string {
	salt := make([]byte, 12)
	_, _ = rand.Read(salt)
	sum := sha1.Sum(append([]byte(password), salt...))
	return "{SSHA}" + base64.StdEncoding.EncodeToString(append(sum[:], salt...))
}

func validNet(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

func cleanList(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// validateOptions проверяет всё, что из настроек попадает в конфиг, и хеширует новые пароли.
func validateOptions(s *store.Site) error {
	o := &s.Options
	for _, l := range []struct {
		name string
		v    *[]string
	}{{"обслуживания", &o.MaintenanceAllow}, {"разрешённых адресов", &o.Allow}, {"запрещённых адресов", &o.Deny}} {
		*l.v = cleanList(*l.v)
		for _, a := range *l.v {
			if !validNet(a) {
				return fmt.Errorf("список %s: %q не похоже на IP-адрес или сеть", l.name, a)
			}
		}
	}
	if o.HSTS < 0 || o.HSTS > 63072000 {
		return fmt.Errorf("HSTS: срок от 0 до 63072000 секунд")
	}
	if o.HSTS > 0 && s.CertID == "" {
		return fmt.Errorf("HSTS имеет смысл только с сертификатом")
	}
	switch o.TryFiles {
	case "", "static", "spa":
	case "front":
		if s.PHPVersion == "" {
			return fmt.Errorf("фронт-контроллер требует PHP")
		}
	default:
		return fmt.Errorf("неизвестный вариант try_files %q", o.TryFiles)
	}
	o.Index = cleanList(o.Index)
	for _, f := range o.Index {
		if !fileNameRe.MatchString(f) {
			return fmt.Errorf("некорректное имя индексного файла %q", f)
		}
	}
	for _, p := range []string{o.Page404, o.Page50x} {
		if p != "" && !pathRe.MatchString(p) {
			return fmt.Errorf("страница ошибки: путь вида /404.html, получено %q", p)
		}
	}
	if o.RateLimit < 0 || o.RateLimit > 100000 || o.RateBurst < 0 || o.RateBurst > 100000 || o.ConnLimit < 0 || o.ConnLimit > 100000 {
		return fmt.Errorf("лимиты должны быть от 0 до 100000")
	}
	for i := range o.Headers {
		h := &o.Headers[i]
		h.Name, h.Value = strings.TrimSpace(h.Name), strings.TrimSpace(h.Value)
		if !hdrNameRe.MatchString(h.Name) {
			return fmt.Errorf("некорректное имя заголовка %q", h.Name)
		}
		// $ запрещён: иначе значение сможет обращаться к переменным nginx
		if h.Value == "" || len(h.Value) > 2000 || strings.ContainsAny(h.Value, "\"\\$\r\n\x00") {
			return fmt.Errorf("заголовок %s: значение не может быть пустым и содержать кавычки, \\ или $", h.Name)
		}
	}
	o.CORSOrigins = cleanList(o.CORSOrigins)
	for _, c := range o.CORSOrigins {
		if c != "*" && !originRe.MatchString(c) {
			return fmt.Errorf("CORS: ожидается https://example.com или *, получено %q", c)
		}
		if c == "*" && len(o.CORSOrigins) > 1 {
			return fmt.Errorf("CORS: * нельзя сочетать с другими адресами")
		}
	}
	seen := map[string]bool{}
	for i := range o.AuthUsers {
		u := &o.AuthUsers[i]
		if !authUserRe.MatchString(u.Name) || seen[u.Name] {
			return fmt.Errorf("некорректное или повторяющееся имя пользователя %q", u.Name)
		}
		seen[u.Name] = true
		if u.Password != "" {
			if len(u.Password) < 8 {
				return fmt.Errorf("пароль пользователя %s: не меньше 8 символов", u.Name)
			}
			u.Hash, u.Password = SSHA(u.Password), ""
		}
		if !strings.HasPrefix(u.Hash, "{SSHA}") || strings.ContainsAny(u.Hash, ":\r\n") {
			return fmt.Errorf("задайте пароль пользователю %s", u.Name)
		}
	}
	if len(o.AuthUsers) > 0 && s.Protected {
		return fmt.Errorf("вход по паролю nginx и защита входом через панель несовместимы: выберите одно")
	}
	if (len(o.AuthUsers) > 0 || o.DefaultServer || o.Maintenance) && !siteIDRe.MatchString(s.ID) && s.ID != "" {
		return fmt.Errorf("некорректный идентификатор сайта")
	}
	if c := &o.Cache; c.Zone != "" {
		if s.PHPVersion == "" || !objNameRe.MatchString(c.Zone) {
			return fmt.Errorf("кэш PHP требует PHP и существующую зону кэша")
		}
		if c.Valid == "" {
			c.Valid = "10m"
		}
		if !durRe.MatchString(c.Valid) {
			return fmt.Errorf("срок кэша вида 10m или 1h")
		}
		c.SkipCookies, c.SkipPaths = cleanList(c.SkipCookies), cleanList(c.SkipPaths)
		for _, v := range c.SkipCookies {
			if !cookieRe.MatchString(v) {
				return fmt.Errorf("имя cookie %q: буквы, цифры, _ и -", v)
			}
		}
		for _, v := range c.SkipPaths {
			if !pathRe.MatchString(v) {
				return fmt.Errorf("путь исключения кэша %q должен начинаться с /", v)
			}
		}
	}
	switch o.AccessLog {
	case "", "off":
	case "json":
		if !siteIDRe.MatchString(s.ID) && s.ID != "" {
			return fmt.Errorf("некорректный идентификатор сайта")
		}
	default:
		if name, ok := strings.CutPrefix(o.AccessLog, "format:"); ok && objNameRe.MatchString(name) {
			break
		}
		return fmt.Errorf("неизвестный формат журнала %q", o.AccessLog)
	}
	if p := &o.Pool; p.Enabled {
		if s.PHPVersion == "" {
			return fmt.Errorf("отдельный пул PHP требует выбранной версии PHP")
		}
		if p.MaxChildren == 0 {
			p.MaxChildren = 5
		}
		if p.MaxChildren < 1 || p.MaxChildren > 200 || p.MaxExecution < 0 || p.MaxExecution > 3600 {
			return fmt.Errorf("пул PHP: процессов 1–200, время выполнения 0–3600 с")
		}
		for _, v := range []string{p.MemoryLimit, p.UploadMax} {
			if v != "" && !phpSizeRe.MatchString(v) {
				return fmt.Errorf("пул PHP: размер вида 128M или 1G, получено %q", v)
			}
		}
	}
	if o.CanonicalHost && len(s.Aliases) == 0 {
		return fmt.Errorf("перенаправление алиасов включено, а алиасов нет")
	}
	return nil
}

func (m *Manager) authPath(domain string) string {
	return filepath.Join(m.confDir(), "gsp-auth", domain+".htpasswd")
}

// writeAuth сохраняет файл паролей: читать его может только root и веб-сервер.
func (m *Manager) writeAuth(s store.Site) error {
	p := m.authPath(s.Domain)
	if len(s.Options.AuthUsers) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var b strings.Builder
	for _, u := range s.Options.AuthUsers {
		b.WriteString(u.Name + ":" + u.Hash + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := atomicWrite(p, []byte(b.String()), 0o640); err != nil {
		return err
	}
	if !m.Run.DryRun && m.Cfg.WebUser != "" {
		g, err := user.Lookup(m.Cfg.WebUser)
		if err != nil {
			return fmt.Errorf("пользователь веб-сервера: %w", err)
		}
		gid, err := strconv.Atoi(g.Gid)
		if err != nil {
			return err
		}
		return os.Chown(p, 0, gid)
	}
	return nil
}

// securityHeaders — набор, который безопасен почти для любого сайта.
var securityHeaders = []string{
	`X-Content-Type-Options "nosniff"`,
	`X-Frame-Options "SAMEORIGIN"`,
	`Referrer-Policy "strict-origin-when-cross-origin"`,
}

func optVar(prefix string, s store.Site) string { return "gsp_" + prefix + "_" + s.ID }

// httpLevel — то, что должно стоять вне server: зоны лимитов и переменные.
func httpLevel(s store.Site) string {
	o := s.Options
	var b strings.Builder
	if o.AccessLog == "json" {
		fmt.Fprintf(&b, "log_format %s escape=json '{\"time\":\"$time_iso8601\",\"ip\":\"$remote_addr\",\"method\":\"$request_method\",\"uri\":\"$request_uri\",'\n"+
			"    '\"status\":$status,\"bytes\":$body_bytes_sent,\"time_s\":$request_time,\"referer\":\"$http_referer\",\"agent\":\"$http_user_agent\"}';\n", optVar("json", s))
	}
	if o.RateLimit > 0 {
		fmt.Fprintf(&b, "limit_req_zone $binary_remote_addr zone=%s:10m rate=%dr/s;\n", optVar("req", s), o.RateLimit)
	}
	if o.ConnLimit > 0 {
		fmt.Fprintf(&b, "limit_conn_zone $binary_remote_addr zone=%s:10m;\n", optVar("conn", s))
	}
	if o.Maintenance {
		fmt.Fprintf(&b, "geo $%s {\n    default 1;\n", optVar("maint", s))
		for _, a := range o.MaintenanceAllow {
			fmt.Fprintf(&b, "    %s 0;\n", a)
		}
		b.WriteString("}\n")
	}
	if len(o.CORSOrigins) > 0 && o.CORSOrigins[0] != "*" {
		fmt.Fprintf(&b, "map $http_origin $%s {\n    default \"\";\n", optVar("cors", s))
		for _, c := range o.CORSOrigins {
			fmt.Fprintf(&b, "    \"%s\" $http_origin;\n", c)
		}
		b.WriteString("}\n")
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

// headerLines — все add_header уровня server. Их приходится повторять в location
// со своими add_header, иначе nginx их там потеряет.
func headerLines(s store.Site, https bool) []string {
	o := s.Options
	var out []string
	if o.SecurityHeaders {
		for _, h := range securityHeaders {
			out = append(out, "add_header "+h+" always;")
		}
	}
	if https && o.HSTS > 0 {
		v := "max-age=" + strconv.Itoa(o.HSTS)
		if o.HSTSSubdomains {
			v += "; includeSubDomains"
		}
		out = append(out, `add_header Strict-Transport-Security "`+v+`" always;`)
	}
	if o.CSP != "" {
		name := "Content-Security-Policy"
		if o.CSPReportOnly {
			name += "-Report-Only"
		}
		out = append(out, "add_header "+name+` "`+o.CSP+`" always;`)
	}
	if https && o.HTTP3 {
		out = append(out, `add_header Alt-Svc 'h3=":443"; ma=86400' always;`)
	}
	for _, h := range o.Headers {
		out = append(out, "add_header "+h.Name+` "`+h.Value+`" always;`)
	}
	if len(o.CORSOrigins) > 0 {
		v := `"*"`
		if o.CORSOrigins[0] != "*" {
			v = "$" + optVar("cors", s)
			out = append(out, `add_header Vary "Origin" always;`)
		}
		out = append(out,
			"add_header Access-Control-Allow-Origin "+v+" always;",
			`add_header Access-Control-Allow-Methods "GET, POST, PUT, PATCH, DELETE, OPTIONS" always;`,
			`add_header Access-Control-Allow-Headers "Content-Type, Authorization" always;`)
	}
	return out
}

// serverOptions — директивы server-блока: обслуживание, доступ, лимиты, ошибки, заголовки.
func serverOptions(s store.Site, https bool, authFile string) string {
	o := s.Options
	var l strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&l, "    "+format+"\n", a...) }
	for _, h := range headerLines(s, https) {
		line("%s", h)
	}
	if o.Maintenance {
		line("error_page 503 @gsp_maintenance;")
		line("if ($%s) {", optVar("maint", s))
		line("    return 503;")
		line("}")
		line("location @gsp_maintenance {")
		line("    default_type text/html;")
		line("    add_header Retry-After 600 always;")
		line(`    return 503 "<!doctype html><meta charset=utf-8><title>Технические работы</title><h1>Сайт временно на обслуживании</h1>";`)
		line("}")
	}
	for _, a := range o.Deny {
		line("deny %s;", a)
	}
	if len(o.Allow) > 0 {
		for _, a := range o.Allow {
			line("allow %s;", a)
		}
		line("deny all;")
	}
	if len(o.AuthUsers) > 0 {
		line(`auth_basic "Вход";`)
		line("auth_basic_user_file %s;", authFile)
	}
	if o.RateLimit > 0 {
		burst := o.RateBurst
		if burst == 0 {
			burst = o.RateLimit * 2
		}
		line("limit_req zone=%s burst=%d nodelay;", optVar("req", s), burst)
		line("limit_req_status 429;")
	}
	if o.ConnLimit > 0 {
		line("limit_conn %s %d;", optVar("conn", s), o.ConnLimit)
		line("limit_conn_status 429;")
	}
	if o.Page404 != "" {
		line("error_page 404 %s;", o.Page404)
	}
	if o.Page50x != "" {
		line("error_page 500 502 504 %s;", o.Page50x)
	}
	return l.String()
}

// rootLocation — location / для сайта с файлами.
func rootLocation(s store.Site) string {
	try := "$uri $uri/ =404"
	switch {
	case s.Options.TryFiles == "spa":
		try = "$uri $uri/ /index.html"
	case s.Options.TryFiles == "front", s.Options.TryFiles == "" && s.PHPVersion != "":
		try = "$uri $uri/ /index.php?$args"
	}
	auto := ""
	if s.Options.Autoindex {
		auto = "        autoindex on;\n"
	}
	return "\n    location / {\n        try_files " + try + ";\n" + auto + "    }\n"
}

func listenLines(s store.Site, https bool) string {
	port, flags := "80", ""
	if https {
		port, flags = "443", " ssl http2"
	}
	if s.Options.DefaultServer {
		flags += " default_server"
	}
	out := "    listen " + port + flags + ";\n"
	if s.Options.IPv6 {
		out += "    listen [::]:" + port + flags + ";\n"
	}
	if https && s.Options.HTTP3 {
		out += "    listen 443 quic;\n"
		if s.Options.IPv6 {
			out += "    listen [::]:443 quic;\n"
		}
	}
	return out
}

// RestoreAuth переписывает файл паролей из настроек сайта.
func (m *Manager) RestoreAuth(s store.Site) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeAuth(s)
}

func accessLog(s store.Site, logDir string) string {
	if s.Options.AccessLog == "off" {
		return "off"
	}
	v := logDir + "/" + s.Domain + ".access.log"
	format := ""
	if s.Options.AccessLog == "json" {
		format = " " + optVar("json", s)
	} else if name, ok := strings.CutPrefix(s.Options.AccessLog, "format:"); ok {
		format = " " + name
	}
	if s.Options.LogBuffer {
		if format == "" {
			format = " combined"
		}
		format += " buffer=32k flush=5s"
	}
	return v + format
}

// cacheSkip — условия, при которых ответ PHP не берётся из кэша и не кладётся в него.
func cacheSkip(s store.Site) string {
	c := s.Options.Cache
	if c.Zone == "" || s.PHPVersion == "" {
		return ""
	}
	var b strings.Builder
	v := "$" + optVar("skip", s)
	cond := func(expr string) { fmt.Fprintf(&b, "    if (%s) {\n        set %s 1;\n    }\n", expr, v) }
	fmt.Fprintf(&b, "    set %s \"\";\n", v)
	cond("$request_method !~ ^(GET|HEAD)$")
	cond("$http_authorization")
	if len(c.SkipCookies) > 0 {
		cond(`$http_cookie ~* "(` + strings.Join(c.SkipCookies, "|") + `)"`)
	}
	for _, p := range c.SkipPaths {
		cond(`$request_uri ~ "^` + regexp.QuoteMeta(p) + `"`)
	}
	return b.String()
}

func cacheDirectives(s store.Site, https bool) string {
	c := s.Options.Cache
	if c.Zone == "" {
		return ""
	}
	v := "$" + optVar("skip", s)
	var b strings.Builder
	line := func(f string, a ...any) { fmt.Fprintf(&b, "        "+f+"\n", a...) }
	line("fastcgi_cache %s;", c.Zone)
	line(`fastcgi_cache_key "$scheme$request_method$host$request_uri";`)
	line("fastcgi_cache_valid 200 301 302 %s;", c.Valid)
	line("fastcgi_cache_bypass %s;", v)
	line("fastcgi_no_cache %s;", v)
	line("fastcgi_cache_use_stale error timeout updating;")
	line("add_header X-Cache-Status $upstream_cache_status always;")
	for _, h := range append(headerLines(s, https), serverHeaders(s.Extra)...) {
		line("%s", h)
	}
	return b.String()
}
