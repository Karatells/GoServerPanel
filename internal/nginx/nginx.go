// Package nginx: генерация конфигов виртуальных хостов, проверка `nginx -t`, откат при ошибке.
package nginx

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"goserverpanel/internal/config"
	"goserverpanel/internal/execx"
	"goserverpanel/internal/store"
)

var (
	DomainRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	pathRe     = regexp.MustCompile(`^/[A-Za-z0-9._~\-/]*$`)
	redirToRe  = regexp.MustCompile(`^(https?://|/)[^\s"';{}$\\]*$`)
	maxBodyRe  = regexp.MustCompile(`^\d{1,5}[kKmMgG]?$`)
	phpVerRe   = regexp.MustCompile(`^\d\.\d$`)
	hostPortRe = regexp.MustCompile(`^[A-Za-z0-9._\-]+(:\d{1,5})?$|^\[[0-9A-Fa-f:]+\](:\d{1,5})?$`)
)

type TLS struct {
	Cert, Key     string
	ClientCA, CRL string // для входа по клиентским сертификатам
}

type Manager struct {
	Cfg *config.Config
	Run *execx.Runner

	PidFile    string        // по умолчанию /run/nginx.pid
	ReloadWait time.Duration // сколько ждать новых рабочих процессов

	HistoryDir string       // каталог истории версий; пусто — не вести
	CacheDir   string       // каталог кэшей; по умолчанию /var/cache/nginx/gsp
	OnRevert   func([]byte) // возвращает настройки панели после отката

	mu    sync.Mutex  // очередь изменений конфигурации
	timer *time.Timer // автооткат неподтверждённого изменения
}

var optsNone = execx.Opts{}

// Validate проверяет и нормализует пользовательский ввод (всё, что попадает в конфиг).
func Validate(s *store.Site, wwwRoot string) error {
	s.Domain = strings.ToLower(strings.TrimSpace(s.Domain))
	if len(s.Domain) > 253 || !DomainRe.MatchString(s.Domain) {
		return fmt.Errorf("некорректный домен %q", s.Domain)
	}
	seen := map[string]bool{s.Domain: true}
	aliases := []string{}
	for _, a := range s.Aliases {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" || seen[a] {
			continue
		}
		if len(a) > 253 || !DomainRe.MatchString(a) {
			return fmt.Errorf("некорректный алиас %q", a)
		}
		seen[a] = true
		aliases = append(aliases, a)
	}
	s.Aliases = aliases
	if s.Root != "" {
		s.Root = filepath.Clean(s.Root)
		root := filepath.Clean(wwwRoot)
		if !strings.HasPrefix(s.Root, root+string(filepath.Separator)) {
			return fmt.Errorf("корневая директория должна находиться внутри %s", root)
		}
		if strings.ContainsAny(s.Root, " \t\n\"';{}$\\") {
			return fmt.Errorf("недопустимые символы в пути корня")
		}
	}
	if s.PHPVersion != "" && !phpVerRe.MatchString(s.PHPVersion) {
		return fmt.Errorf("некорректная версия PHP %q", s.PHPVersion)
	}
	if s.PHPVersion != "" && s.Root == "" {
		return fmt.Errorf("для PHP нужна корневая директория")
	}
	if s.MaxBody == "" {
		s.MaxBody = "64m"
	}
	if !maxBodyRe.MatchString(s.MaxBody) {
		return fmt.Errorf("некорректный client_max_body_size")
	}
	for i := range s.Proxies {
		p := &s.Proxies[i]
		if p.Path == "" {
			p.Path = "/"
		}
		if !pathRe.MatchString(p.Path) {
			return fmt.Errorf("некорректный путь прокси %q", p.Path)
		}
		if len(p.Upstreams) == 0 {
			return fmt.Errorf("для прокси %q не указан upstream", p.Path)
		}
		if len(p.Upstreams) > 16 {
			return fmt.Errorf("слишком много upstream-серверов")
		}
		var scheme string
		if err := validateProxy(p); err != nil {
			return err
		}
		for i, raw := range p.Upstreams {
			addr, params := splitUpstream(raw)
			for _, v := range params {
				if !upParamRe.MatchString(v) {
					return fmt.Errorf("неизвестный параметр upstream %q (есть weight=, max_fails=, fail_timeout=, max_conns=, backup, down)", v)
				}
			}
			p.Upstreams[i] = strings.Join(append([]string{addr}, params...), " ")
			u, err := url.Parse(addr)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !hostPortRe.MatchString(u.Host) || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("некорректный upstream %q (ожидается http(s)://host:port)", raw)
			}
			if len(p.Upstreams) > 1 && (u.Path != "" && u.Path != "/") {
				return fmt.Errorf("при балансировке upstream не может содержать путь")
			}
			if scheme != "" && scheme != u.Scheme {
				return fmt.Errorf("все upstream одной группы должны использовать одну схему")
			}
			scheme = u.Scheme
			if strings.ContainsAny(u.Path, " \t\"';{}$\\") {
				return fmt.Errorf("недопустимые символы в upstream")
			}
		}
		switch p.Balance {
		case "", "round_robin", "least_conn", "ip_hash":
		default:
			return fmt.Errorf("неизвестный алгоритм балансировки %q", p.Balance)
		}
	}
	for _, r := range s.Redirects {
		if !pathRe.MatchString(r.From) || !redirToRe.MatchString(r.To) {
			return fmt.Errorf("некорректный редирект %q → %q", r.From, r.To)
		}
		if r.Code != 301 && r.Code != 302 && r.Code != 307 && r.Code != 308 {
			return fmt.Errorf("код редиректа должен быть 301/302/307/308")
		}
	}
	if err := checkRedirects(s.Redirects); err != nil {
		return err
	}
	if err := validateOptions(s); err != nil {
		return err
	}
	if err := validateSecurity(s); err != nil {
		return err
	}
	if err := validateLocations(s, wwwRoot); err != nil {
		return err
	}
	s.Extra = strings.TrimSpace(strings.ReplaceAll(s.Extra, "\r\n", "\n"))
	if err := validateExtra(s.Extra); err != nil {
		return err
	}
	if s.Root == "" && len(s.Proxies) == 0 && s.RawConfig == "" {
		return fmt.Errorf("укажите корневую директорию или правило прокси")
	}
	if s.Protected && s.RawConfig != "" {
		return fmt.Errorf("защита входом не работает с ручным конфигом: верните генерируемый конфиг или отключите защиту")
	}
	return nil
}

// validateExtra: свои директивы не должны выходить за пределы server-блока.
func validateExtra(x string) error {
	if len(x) > 16*1024 {
		return fmt.Errorf("свои директивы nginx: не больше 16 КБ")
	}
	if strings.ContainsRune(x, 0) {
		return fmt.Errorf("свои директивы nginx: недопустимый символ")
	}
	if _, err := Parse(x); err != nil {
		return fmt.Errorf("свои директивы nginx: %w", err)
	}
	return nil
}

// serverHeaders — add_header уровня server из своих директив: nginx не наследует их
// в location, где есть собственный add_header, поэтому генератор повторяет их там.
func serverHeaders(extra string) []string {
	f, err := Parse(extra)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range f.Nodes {
		if !n.IsBlk && n.Name == "add_header" {
			out = append(out, "add_header "+n.Value()+";")
		}
	}
	return out
}

// GateAddr возвращает host:port, по которому nginx обращается к панели (из listen).
func GateAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// gateBlock — директивы общей авторизации: каждый запрос проверяется панелью (auth_request),
// без входа посетитель попадает на страницу /_gsp/login. Если панель недоступна, доступ закрыт.
func gateBlock(gate string) string {
	hdr := "        proxy_set_header X-Gate-Host $host;\n        proxy_set_header X-Real-IP $remote_addr;\n        proxy_set_header X-Forwarded-Proto $scheme;\n"
	return "\n    # --- GoServerPanel: защита входом ---\n" +
		"    auth_request /_gsp/verify;\n    error_page 401 = @gsp_login;\n" +
		"\n    location = /_gsp/verify {\n        internal;\n        auth_request off;\n        proxy_pass https://" + gate + "/gate/verify;\n" +
		"        proxy_pass_request_body off;\n        proxy_set_header Content-Length \"\";\n" + hdr + "    }\n" +
		"\n    location ^~ /_gsp/ {\n        auth_request off;\n        proxy_pass https://" + gate + "/gate/;\n" + hdr + "    }\n" +
		"\n    location @gsp_login {\n        return 302 /_gsp/login?next=$request_uri;\n    }\n"
}

func upstreamName(domain string, i int) string {
	return fmt.Sprintf("gsp_%s_%d", domain, i)
}

// Render генерирует конфигурацию сайта.
func Render(s store.Site, tls *TLS, phpSock, logDir, gate string) string {
	return render(s, tls, phpSock, logDir, gate, "/etc/nginx/gsp-auth/"+s.Domain+".htpasswd")
}

// Render генерирует конфиг так же, как он будет записан этим менеджером.
func (m *Manager) Render(s store.Site, tls *TLS, phpSock string) string {
	return render(s, tls, phpSock, m.Cfg.NginxLogDir, GateAddr(m.Cfg.Listen), m.authPath(s.Domain))
}

func render(s store.Site, tls *TLS, phpSock, logDir, gate, authFile string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Managed by GoServerPanel (site %s). Ручные правки будут перезаписаны.\n", s.ID)

	for i, p := range s.Proxies {
		if needsGroup(p) {
			renderUpstream(&b, upstreamName(s.Domain, i), p)
		}
	}

	b.WriteString(httpLevel(s))

	served := append([]string{s.Domain}, s.Aliases...)
	if s.Options.CanonicalHost && len(s.Aliases) > 0 {
		served = served[:1]
	}
	names := strings.Join(served, " ")
	body := func(https bool) string {
		var l strings.Builder
		fmt.Fprintf(&l, "    server_name %s;\n", names)
		fmt.Fprintf(&l, "    client_max_body_size %s;\n", s.MaxBody)
		fmt.Fprintf(&l, "    access_log %s;\n", accessLog(s, logDir))
		fmt.Fprintf(&l, "    error_log %s/%s.error.log;\n", logDir, s.Domain)
		if s.Root != "" {
			index := "index.php index.html index.htm"
			if len(s.Options.Index) > 0 {
				index = strings.Join(s.Options.Index, " ")
			}
			fmt.Fprintf(&l, "    root %s;\n    index %s;\n", s.Root, index)
		}
		l.WriteString(serverOptions(s, https, authFile))
		l.WriteString(securityLines(s))
		// без сертификатов для проверки посетителей сайт закрывается, а не открывается всем
		if s.Options.ClientCA != "" && (tls == nil || tls.ClientCA == "") {
			l.WriteString("    return 503; # вход по сертификату включён, но сертификаты недоступны\n")
		}
		l.WriteString(cacheSkip(s))
		if s.Extra != "" {
			l.WriteString("\n    # свои директивы\n")
			for _, line := range strings.Split(s.Extra, "\n") {
				if strings.TrimSpace(line) == "" {
					l.WriteString("\n")
				} else {
					l.WriteString("    " + strings.TrimRight(line, " \t") + "\n")
				}
			}
		}
		if s.Protected {
			if gate == "" {
				l.WriteString("    return 503; # защита включена, но адрес панели неизвестен\n")
			} else {
				l.WriteString(gateBlock(gate))
			}
		}
		for _, r := range s.Redirects {
			fmt.Fprintf(&l, "\n    location %s {\n        return %d %s;\n    }\n", r.From, r.Code, r.To)
		}
		rootProxied := false
		for i, p := range s.Proxies {
			if p.Path == "/" {
				rootProxied = true
			}
			group := ""
			if needsGroup(p) {
				group = upstreamName(s.Domain, i)
			}
			renderProxy(&l, p, group)
		}
		if s.Root != "" {
			l.WriteString("\n    location ~ /\\.(?!well-known) {\n        deny all;\n    }\n")
		}
		// после запрета скрытых файлов, но раньше кэша статики и PHP: порядок regex важен
		l.WriteString(renderLocations(s, https))
		if s.Root != "" {
			l.WriteString(staticLocations(s, https))
			if !rootProxied && !ownsRoot(s) {
				l.WriteString(rootLocation(s))
			}
			if s.PHPVersion != "" {
				fmt.Fprintf(&l, "\n    location ~ \\.php$ {\n        try_files $uri =404;\n        include fastcgi_params;\n        fastcgi_split_path_info ^(.+\\.php)(/.+)$;\n        fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n        fastcgi_param PATH_INFO $fastcgi_path_info;\n        fastcgi_pass unix:%s;\n%s    }\n", phpSock, fcgiTuning(s.Options)+cacheDirectives(s, https))
			}
		}
		return l.String()
	}

	extra := ""
	if s.Options.CanonicalHost && len(s.Aliases) > 0 {
		extra = strings.Join(s.Aliases, " ")
	}
	if tls != nil && s.ForceHTTPS {
		fmt.Fprintf(&b, "server {\n%s    server_name %s;\n    return 301 https://$host$request_uri;\n}\n\n", listenLines(s, false), strings.Join(append([]string{s.Domain}, s.Aliases...), " "))
	} else {
		fmt.Fprintf(&b, "server {\n%s%s}\n\n", listenLines(s, false), body(false))
		if extra != "" {
			plain := s
			plain.Options.DefaultServer = false
			fmt.Fprintf(&b, "server {\n%s    server_name %s;\n    return 301 $scheme://%s$request_uri;\n}\n\n", listenLines(plain, false), extra, s.Domain)
		}
	}
	if tls != nil {
		ssl := fmt.Sprintf("    ssl_certificate %s;\n    ssl_certificate_key %s;\n    ssl_protocols %s;\n    ssl_prefer_server_ciphers off;\n", tls.Cert, tls.Key, protocols(s.Options))
		if s.Options.ClientCA != "" && tls.ClientCA != "" {
			verify := "on"
			if s.Options.ClientOptional {
				verify = "optional"
			}
			ssl += fmt.Sprintf("    ssl_client_certificate %s;\n    ssl_crl %s;\n    ssl_verify_client %s;\n", tls.ClientCA, tls.CRL, verify)
		}
		fmt.Fprintf(&b, "server {\n%s%s%s}\n", listenLines(s, true), ssl, body(true))
		if extra != "" {
			plain := s
			plain.Options.DefaultServer = false
			fmt.Fprintf(&b, "\nserver {\n%s%s    server_name %s;\n    return 301 https://%s$request_uri;\n}\n", listenLines(plain, true), ssl, extra, s.Domain)
		}
	}
	return b.String()
}

func (m *Manager) Installed() bool { return execx.Exists(m.Cfg.NginxBin) }

// Install устанавливает nginx через apt и включает его.
func (m *Manager) Install(ctx context.Context, w io.Writer) error {
	o := execx.Opts{Stdout: w}
	fmt.Fprintln(w, "→ apt-get update")
	if _, err := m.Run.Do(ctx, o, "apt-get", "update"); err != nil {
		return err
	}
	fmt.Fprintln(w, "→ apt-get install nginx")
	if _, err := m.Run.Do(ctx, o, "apt-get", "install", "-y", "nginx"); err != nil {
		return err
	}
	fmt.Fprintln(w, "→ systemctl enable --now nginx")
	_, err := m.Run.Do(ctx, o, "systemctl", "enable", "--now", "nginx")
	return err
}

func (m *Manager) confPath(domain string) string {
	return filepath.Join(m.Cfg.NginxAvailable, "gsp-"+domain+".conf")
}
func (m *Manager) linkPath(domain string) string {
	return filepath.Join(m.Cfg.NginxEnabled, "gsp-"+domain+".conf")
}

// Apply записывает конфиг сайта; при ошибке изменения не применяются.
func (m *Manager) Apply(ctx context.Context, s store.Site, tls *TLS, phpSock string) (string, error) {
	return m.apply(ctx, s, tls, phpSock, false)
}

// Check проверяет конфиг сайта, не меняя боевые файлы.
func (m *Manager) Check(ctx context.Context, s store.Site, tls *TLS, phpSock string) (string, error) {
	return m.apply(ctx, s, tls, phpSock, true)
}

func (m *Manager) apply(ctx context.Context, s store.Site, tls *TLS, phpSock string, checkOnly bool) (string, error) {
	rendered := s.RawConfig
	if rendered == "" {
		rendered = m.Render(s, tls, phpSock)
	}
	cp := m.confPath(s.Domain)
	link := change{path: m.linkPath(s.Domain), link: cp}
	if !s.Enabled {
		link = change{path: m.linkPath(s.Domain), delete: true}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !checkOnly {
		if p := m.PendingChange(); p != nil {
			return rendered, fmt.Errorf("сначала подтвердите или отмените предыдущее изменение («%s»)", p.What)
		}
		if err := m.writeAuth(s); err != nil {
			return rendered, fmt.Errorf("файл паролей: %w", err)
		}
	}
	_, err := m.commit(ctx, []change{{path: cp, data: []byte(rendered), mode: 0o644}, link}, checkOnly)
	return rendered, err
}

// Remove удаляет конфиг сайта. Если без него nginx не проходит проверку, ничего не меняется.
func (m *Manager) Remove(ctx context.Context, domain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.commit(ctx, []change{
		{path: m.linkPath(domain), delete: true},
		{path: m.confPath(domain), delete: true},
	}, false)
	if err == nil {
		_ = os.Remove(m.authPath(domain))
	}
	return err
}

func (m *Manager) Test(ctx context.Context) (string, error) {
	return m.Run.Do(ctx, execx.Opts{}, m.Cfg.NginxBin, "-t")
}

func (m *Manager) Reload(ctx context.Context) error {
	if _, err := m.Run.Do(ctx, execx.Opts{}, "systemctl", "reload", "nginx"); err == nil {
		return nil
	}
	_, err := m.Run.Do(ctx, execx.Opts{}, m.Cfg.NginxBin, "-s", "reload")
	return err
}

// TailLog возвращает последние n строк access/error лога сайта.
func (m *Manager) TailLog(domain, kind string, n int) (string, error) {
	if !DomainRe.MatchString(domain) || (kind != "access" && kind != "error") {
		return "", fmt.Errorf("некорректные параметры")
	}
	if n <= 0 || n > 5000 {
		n = 200
	}
	return tailFile(filepath.Join(m.Cfg.NginxLogDir, domain+"."+kind+".log"), n)
}

func tailFile(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	const window = 2 << 20
	off := st.Size() - window
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err.Error() != "EOF" {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n"), nil
}

func protocols(o store.SiteOptions) string {
	if o.TLS13Only {
		return "TLSv1.3"
	}
	return "TLSv1.2 TLSv1.3"
}

func fcgiTuning(o store.SiteOptions) string {
	var b strings.Builder
	if o.FcgiTimeout > 0 {
		fmt.Fprintf(&b, "        fastcgi_read_timeout %ds;\n        fastcgi_send_timeout %ds;\n", o.FcgiTimeout, o.FcgiTimeout)
	}
	if o.FcgiBigBuffers {
		b.WriteString("        fastcgi_buffers 16 32k;\n        fastcgi_buffer_size 64k;\n        fastcgi_busy_buffers_size 128k;\n")
	}
	return b.String()
}
