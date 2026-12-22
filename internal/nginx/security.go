package nginx

// Защита домена: mTLS, методы, хотлинки, CSP, сроки кэша статики.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"goserverpanel/internal/store"
)

var (
	extListRe  = regexp.MustCompile(`^[a-z0-9]{1,10}(\|[a-z0-9]{1,10})*$`)
	cacheForRe = regexp.MustCompile(`^(off|max|epoch|\d{1,6}[smhdwMy])$`)
	methods    = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	mediaExt   = []string{"jpg", "jpeg", "gif", "png", "webp", "avif", "svg", "mp4", "webm"}
	staticExt  = []string{"css", "js", "jpg", "jpeg", "gif", "png", "svg", "ico", "webp", "woff", "woff2", "ttf", "eot"}
)

func validateSecurity(s *store.Site) error {
	o := &s.Options
	if o.ClientCA != "" {
		if !siteIDRe.MatchString(o.ClientCA) && o.ClientCA != "default" {
			return fmt.Errorf("некорректный идентификатор CA")
		}
		if s.CertID == "" || !s.ForceHTTPS {
			return fmt.Errorf("вход по клиентскому сертификату требует сертификата сайта и перенаправления на HTTPS")
		}
	}
	o.Methods = cleanList(o.Methods)
	for i, m := range o.Methods {
		o.Methods[i] = strings.ToUpper(m)
		if !slices.Contains(methods, o.Methods[i]) {
			return fmt.Errorf("неизвестный метод %q", m)
		}
	}
	o.HotlinkAllow = cleanList(o.HotlinkAllow)
	for _, d := range o.HotlinkAllow {
		if !DomainRe.MatchString(strings.TrimPrefix(d, "*.")) {
			return fmt.Errorf("защита от хотлинков: %q не похоже на домен", d)
		}
	}
	o.CSP = strings.TrimSpace(o.CSP)
	if len(o.CSP) > 4000 || strings.ContainsAny(o.CSP, "\"\\$\r\n\x00") {
		return fmt.Errorf("Content-Security-Policy: одна строка без двойных кавычек, \\ и $")
	}
	for i := range o.StaticRules {
		r := &o.StaticRules[i]
		r.Ext = strings.Join(strings.FieldsFunc(strings.ToLower(r.Ext), func(c rune) bool { return c == ' ' || c == ',' || c == '|' || c == '.' }), "|")
		if !extListRe.MatchString(r.Ext) || !cacheForRe.MatchString(r.Expires) {
			return fmt.Errorf("срок кэша по типам: расширения вида jpg png и срок вида 30d (получено %q → %q)", r.Ext, r.Expires)
		}
	}
	if len(o.StaticRules) > 20 {
		return fmt.Errorf("слишком много правил кэша")
	}
	if o.FcgiTimeout < 0 || o.FcgiTimeout > 3600 {
		return fmt.Errorf("таймаут PHP: 0–3600 секунд")
	}
	return nil
}

func securityLines(s store.Site) string {
	o := s.Options
	var b strings.Builder
	if o.NoSymlinks {
		b.WriteString("    disable_symlinks if_not_owner;\n")
	}
	if len(o.Methods) > 0 {
		fmt.Fprintf(&b, "    if ($request_method !~ ^(%s)$) {\n        return 405;\n    }\n", strings.Join(o.Methods, "|"))
	}
	return b.String()
}

// staticLocations — location для статики: свои сроки, хотлинки, общий кэш. Порядок важен.
func staticLocations(s store.Site, https bool) string {
	o := s.Options
	var b strings.Builder
	block := func(exts []string, expires string, media bool) {
		if len(exts) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n    location ~* \\.(?:%s)$ {\n", strings.Join(exts, "|"))
		if o.HotlinkProtect && media {
			fmt.Fprintf(&b, "        valid_referers none blocked server_names %s;\n        if ($invalid_referer) {\n            return 403;\n        }\n", strings.Join(o.HotlinkAllow, " "))
		}
		if expires != "" {
			fmt.Fprintf(&b, "        expires %s;\n", expires)
			if expires != "off" {
				b.WriteString("        access_log off;\n        add_header Cache-Control \"public\";\n")
				for _, h := range append(headerLines(s, https), serverHeaders(s.Extra)...) {
					b.WriteString("        " + h + "\n")
				}
			}
		}
		b.WriteString("    }\n")
	}
	used := map[string]bool{}
	for _, r := range o.StaticRules {
		exts := []string{}
		media := false
		for _, e := range strings.Split(r.Ext, "|") {
			if !used[e] {
				used[e] = true
				exts = append(exts, e)
				media = media || slices.Contains(mediaExt, e)
			}
		}
		block(exts, r.Expires, media)
	}
	general := ""
	if s.Cache {
		general = "30d"
	}
	if o.HotlinkProtect {
		var media []string
		for _, e := range mediaExt {
			if !used[e] {
				used[e] = true
				media = append(media, e)
			}
		}
		block(media, general, true)
	}
	if s.Cache {
		var rest []string
		for _, e := range staticExt {
			if !used[e] {
				rest = append(rest, e)
			}
		}
		block(rest, general, false)
	}
	return b.String()
}
