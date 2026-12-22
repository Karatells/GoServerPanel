package nginx

// Маршруты (location) и расширенные параметры прокси.

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"goserverpanel/internal/store"
)

var (
	upParamRe  = regexp.MustCompile(`^(weight=[1-9]\d{0,3}|max_fails=\d{1,4}|fail_timeout=\d{1,4}[smh]?|max_conns=\d{1,6}|backup|down)$`)
	expiresRe  = regexp.MustCompile(`^(off|max|epoch|\d{1,5}[smhdwMy]?)$`)
	phpPathEnd = regexp.MustCompile(`(?i)\.php\d?$`)
)

// splitUpstream разделяет «http://host:port weight=3 backup» на адрес и параметры.
func splitUpstream(raw string) (addr string, params []string) {
	f := strings.Fields(raw)
	if len(f) == 0 {
		return "", nil
	}
	return f[0], f[1:]
}

// needsGroup: параметры серверов и keepalive задаются только в блоке upstream.
func needsGroup(p store.ProxyRule) bool {
	if len(p.Upstreams) > 1 || p.Keepalive > 0 {
		return true
	}
	_, params := splitUpstream(p.Upstreams[0])
	return len(params) > 0
}

func validateProxy(p *store.ProxyRule) error {
	for _, v := range []int{p.ConnectTimeout, p.ReadTimeout, p.SendTimeout} {
		if v < 0 || v > 86400 {
			return fmt.Errorf("таймауты прокси: от 0 до 86400 секунд")
		}
	}
	if p.CacheZone != "" {
		if p.CacheValid == "" {
			p.CacheValid = "10m"
		}
		if !objNameRe.MatchString(p.CacheZone) || !durRe.MatchString(p.CacheValid) || p.WebSocket {
			return fmt.Errorf("кэш прокси: имя зоны, срок вида 10m; с WebSocket не совмещается")
		}
	}
	if p.Keepalive < 0 || p.Keepalive > 1024 {
		return fmt.Errorf("keepalive: от 0 до 1024")
	}
	for i := range p.Headers {
		h := &p.Headers[i]
		h.Name, h.Value = strings.TrimSpace(h.Name), strings.TrimSpace(h.Value)
		if !hdrNameRe.MatchString(h.Name) || len(h.Value) > 2000 || strings.ContainsAny(h.Value, "\"\\\r\n\x00") {
			return fmt.Errorf("заголовок прокси %q: недопустимое имя или значение", h.Name)
		}
	}
	return nil
}

// cleanRegex: выражение пишется в кавычках, поэтому не должно их закрывать.
func cleanRegex(s string) bool {
	if s == "" || len(s) > 200 || strings.ContainsAny(s, "\"\r\n\t\x00") {
		return false
	}
	tail := len(s) - len(strings.TrimRight(s, `\`))
	return tail%2 == 0
}

func validateLocations(s *store.Site, wwwRoot string) error {
	if len(s.Options.Locations) > 64 {
		return fmt.Errorf("слишком много маршрутов")
	}
	seen := map[string]bool{}
	for i := range s.Options.Locations {
		l := &s.Options.Locations[i]
		l.Path, l.Extra = strings.TrimSpace(l.Path), strings.TrimSpace(strings.ReplaceAll(l.Extra, "\r\n", "\n"))
		switch l.Action {
		case "files", "custom":
		case "redirect", "status", "deny":
			// обычный префикс уступает regex-location, и .php под ним обошли бы запрет
			if l.Match == "" {
				l.Match = "^~"
			}
		default:
			return fmt.Errorf("маршрут %q: неизвестное действие %q", l.Path, l.Action)
		}
		switch l.Match {
		case "", "=", "^~":
			if !pathRe.MatchString(l.Path) {
				return fmt.Errorf("маршрут: некорректный путь %q", l.Path)
			}
		case "~", "~*":
			if !cleanRegex(l.Path) {
				return fmt.Errorf("маршрут: недопустимое регулярное выражение %q", l.Path)
			}
		default:
			return fmt.Errorf("маршрут: неизвестный тип %q", l.Match)
		}
		key := l.Match + " " + l.Path
		if l.Match == "" || l.Match == "^~" {
			key = "prefix " + l.Path
		}
		if seen[key] {
			return fmt.Errorf("маршрут %q задан дважды", l.Path)
		}
		seen[key] = true
		for _, p := range s.Proxies {
			if (l.Match == "" || l.Match == "^~") && p.Path == l.Path {
				return fmt.Errorf("путь %q уже занят правилом прокси", l.Path)
			}
		}
		switch l.Action {
		case "files":
			if l.TryFiles != "" && l.TryFiles != "spa" {
				return fmt.Errorf("маршрут %q: неизвестный вариант try_files", l.Path)
			}
			if l.TryFiles == "spa" && (l.Match == "~" || l.Match == "~*" || !strings.HasSuffix(l.Path, "/")) {
				return fmt.Errorf("маршрут %q: для SPA нужен путь-префикс, оканчивающийся на /", l.Path)
			}
			if l.Expires != "" && !expiresRe.MatchString(l.Expires) {
				return fmt.Errorf("маршрут %q: срок кэша вида 30d, max или off", l.Path)
			}
			if l.Match == "=" && phpPathEnd.MatchString(l.Path) {
				return fmt.Errorf("маршрут %q: PHP-файл нельзя отдавать как обычный — будет виден исходный код", l.Path)
			}
			if l.Alias == "" {
				if s.Root == "" {
					return fmt.Errorf("маршрут %q: у сайта нет корневой директории, укажите каталог", l.Path)
				}
				continue
			}
			if l.Match != "^~" || !strings.HasSuffix(l.Path, "/") {
				return fmt.Errorf("маршрут %q: отдельный каталог работает с типом ^~ и путём, оканчивающимся на /", l.Path)
			}
			dir := filepath.Clean(l.Alias)
			if !strings.HasPrefix(dir, filepath.Clean(wwwRoot)+string(filepath.Separator)) || strings.ContainsAny(dir, " \t\n\"';{}$\\") {
				return fmt.Errorf("маршрут %q: каталог должен быть внутри %s", l.Path, wwwRoot)
			}
			l.Alias = dir + "/"
		case "redirect":
			if !redirToRe.MatchString(l.Target) {
				return fmt.Errorf("маршрут %q: некорректный адрес перенаправления", l.Path)
			}
			if l.Code != 301 && l.Code != 302 && l.Code != 307 && l.Code != 308 {
				return fmt.Errorf("маршрут %q: код перенаправления 301/302/307/308", l.Path)
			}
		case "status":
			switch l.Code {
			case 200, 204, 403, 404, 410, 444, 503:
			default:
				return fmt.Errorf("маршрут %q: код ответа 200, 204, 403, 404, 410, 444 или 503", l.Path)
			}
		case "custom":
			if l.Extra == "" {
				return fmt.Errorf("маршрут %q: добавьте директивы", l.Path)
			}
		}
		if err := validateExtra(l.Extra); err != nil {
			return fmt.Errorf("маршрут %q: %w", l.Path, err)
		}
	}
	return nil
}

// ownsRoot: пользователь сам описал location /, генерируемый не нужен.
func ownsRoot(s store.Site) bool {
	for _, l := range s.Options.Locations {
		if l.Path == "/" && (l.Match == "" || l.Match == "^~") {
			return true
		}
	}
	return false
}

func indent(b *strings.Builder, text, pad string) {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			b.WriteString("\n")
		} else {
			b.WriteString(pad + strings.TrimRight(line, " \t") + "\n")
		}
	}
}

func renderLocations(s store.Site, https bool) string {
	var b strings.Builder
	for _, l := range s.Options.Locations {
		match, path := l.Match+" ", l.Path
		if l.Match == "" {
			match = ""
		}
		if l.Match == "~" || l.Match == "~*" {
			path = `"` + path + `"`
		}
		fmt.Fprintf(&b, "\n    location %s%s {\n", match, path)
		line := func(f string, a ...any) { fmt.Fprintf(&b, "        "+f+"\n", a...) }
		switch l.Action {
		case "files":
			if l.Alias != "" {
				line("alias %s;", l.Alias)
			}
			switch {
			case l.TryFiles == "spa":
				line("try_files $uri $uri/ %sindex.html;", l.Path)
			case l.Alias == "":
				line("try_files $uri $uri/ =404;")
			}
			if l.Autoindex {
				line("autoindex on;")
			}
			if l.Expires != "" {
				line("expires %s;", l.Expires)
			}
			// такие location перехватывают запросы раньше общих правил: не отдаём исходники и скрытые файлы
			if l.Match == "^~" || l.Match == "~" || l.Match == "~*" {
				line(`location ~* "\.php\d?($|/)" {`)
				line("    deny all;")
				line("}")
			}
			if l.Match == "^~" {
				line(`location ~ /\.(?!well-known) {`)
				line("    deny all;")
				line("}")
			}
		case "redirect":
			line("return %d %s;", l.Code, l.Target)
		case "status":
			line("return %d;", l.Code)
		case "deny":
			line("deny all;")
		}
		if l.Extra != "" {
			indent(&b, l.Extra, "        ")
			if len(serverHeaders(l.Extra)) > 0 {
				for _, h := range append(headerLines(s, https), serverHeaders(s.Extra)...) {
					line("%s", h)
				}
			}
		}
		b.WriteString("    }\n")
	}
	return b.String()
}

func renderUpstream(b *strings.Builder, name string, p store.ProxyRule) {
	fmt.Fprintf(b, "upstream %s {\n", name)
	if p.Balance == "least_conn" || p.Balance == "ip_hash" {
		fmt.Fprintf(b, "    %s;\n", p.Balance)
	}
	for _, raw := range p.Upstreams {
		addr, params := splitUpstream(raw)
		u, _ := url.Parse(addr)
		fmt.Fprintf(b, "    server %s;\n", strings.Join(append([]string{u.Host}, params...), " "))
	}
	if p.Keepalive > 0 {
		fmt.Fprintf(b, "    keepalive %d;\n", p.Keepalive)
	}
	b.WriteString("}\n\n")
}

func renderProxy(b *strings.Builder, p store.ProxyRule, group string) {
	addr, _ := splitUpstream(p.Upstreams[0])
	first, _ := url.Parse(addr)
	target := addr
	if group != "" {
		path := first.Path
		if path == "/" && len(p.Upstreams) > 1 {
			path = ""
		}
		target = first.Scheme + "://" + group + path
	}
	// «/» в конце proxy_pass заменяет префикс location на этот путь
	if p.StripPrefix && !strings.HasSuffix(target, "/") {
		target += "/"
	}
	line := func(f string, a ...any) { fmt.Fprintf(b, "        "+f+"\n", a...) }
	fmt.Fprintf(b, "\n    location ^~ %s {\n", p.Path)
	line("proxy_pass %s;", target)
	line("proxy_http_version 1.1;")
	own := map[string]bool{}
	for _, h := range p.Headers {
		own[strings.ToLower(h.Name)] = true
	}
	std := [][2]string{{"Host", "$host"}, {"X-Real-IP", "$remote_addr"}, {"X-Forwarded-For", "$proxy_add_x_forwarded_for"}, {"X-Forwarded-Proto", "$scheme"}}
	if p.WebSocket {
		std = append(std, [2]string{"Upgrade", "$http_upgrade"}, [2]string{"Connection", `"upgrade"`})
	} else {
		std = append(std, [2]string{"Connection", `""`})
	}
	for _, h := range std {
		if !own[strings.ToLower(h[0])] {
			line("proxy_set_header %s %s;", h[0], h[1])
		}
	}
	for _, h := range p.Headers {
		line(`proxy_set_header %s "%s";`, h.Name, h.Value)
	}
	read := p.ReadTimeout
	if read == 0 && p.WebSocket {
		read = 3600
	}
	if p.ConnectTimeout > 0 {
		line("proxy_connect_timeout %ds;", p.ConnectTimeout)
	}
	if read > 0 {
		line("proxy_read_timeout %ds;", read)
	}
	if p.SendTimeout > 0 {
		line("proxy_send_timeout %ds;", p.SendTimeout)
	}
	if p.CacheZone != "" {
		line("proxy_cache %s;", p.CacheZone)
		line(`proxy_cache_key "$scheme$request_method$host$request_uri";`)
		line("proxy_cache_valid 200 301 302 %s;", p.CacheValid)
		line("proxy_cache_bypass $http_authorization;")
		line("proxy_no_cache $http_authorization;")
		line("proxy_cache_use_stale error timeout updating;")
	}
	if p.Retry {
		line("proxy_next_upstream error timeout http_502 http_503 http_504;")
	}
	if p.NoBuffering {
		line("proxy_buffering off;")
		line("proxy_request_buffering off;")
	}
	if first.Scheme == "https" {
		line("proxy_ssl_server_name on;")
		if group != "" {
			line("proxy_ssl_name %s;", first.Hostname())
		}
		if p.VerifyTLS {
			line("proxy_ssl_verify on;")
			line("proxy_ssl_verify_depth 3;")
			line("proxy_ssl_trusted_certificate /etc/ssl/certs/ca-certificates.crt;")
		}
	}
	b.WriteString("    }\n")
}

// checkRedirects: location — это префикс, поэтому «/old» → «/old-new» уже петля.
func checkRedirects(list []store.Redirect) error {
	seen := map[string]bool{}
	for _, r := range list {
		if seen[r.From] {
			return fmt.Errorf("редирект с %q задан дважды", r.From)
		}
		seen[r.From] = true
	}
	next := func(to string) (store.Redirect, bool) {
		var best store.Redirect
		found := false
		if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") {
			return best, false
		}
		to, _, _ = strings.Cut(to, "?")
		for _, r := range list {
			if strings.HasPrefix(to, r.From) && len(r.From) > len(best.From) {
				best, found = r, true
			}
		}
		return best, found
	}
	for _, r := range list {
		visited := map[string]bool{r.From: true}
		for cur := r; ; {
			n, ok := next(cur.To)
			if !ok {
				break
			}
			if visited[n.From] {
				return fmt.Errorf("редирект %q → %q зацикливается", r.From, r.To)
			}
			visited[n.From] = true
			cur = n
		}
	}
	return nil
}
