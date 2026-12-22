package web

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"goserverpanel/internal/nginx"
	"goserverpanel/internal/store"
)

func (a *App) handleNginxSimulate(w http.ResponseWriter, r *http.Request) {
	var in struct{ Config, URL string }
	if !decode(w, r, &in) {
		return
	}
	res, err := nginx.Simulate(in.Config, in.URL)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

// handleUpstreamCheck пробует соединиться с upstream. Только локальные и частные адреса,
// чтобы панель нельзя было использовать для сканирования чужих сетей.
func (a *App) handleUpstreamCheck(w http.ResponseWriter, r *http.Request) {
	var in struct{ Upstream string }
	if !decode(w, r, &in) {
		return
	}
	f := strings.Fields(in.Upstream)
	if len(f) == 0 {
		fail(w, 400, "укажите upstream")
		return
	}
	u, err := url.Parse(f[0])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		fail(w, 400, "ожидается http(s)://host:port")
		return
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	ips, err := net.DefaultResolver.LookupIP(r.Context(), "ip", u.Hostname())
	if err != nil || len(ips) == 0 {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "имя не разрешается: " + u.Hostname()})
		return
	}
	for _, ip := range ips {
		if !ip.IsLoopback() && !ip.IsPrivate() {
			writeJSON(w, 200, map[string]any{"ok": false, "message": "проверяются только локальные и частные адреса, а это " + ip.String()})
			return
		}
	}
	start := time.Now()
	// соединяемся с уже проверенным адресом, а не с именем
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(ips[0].String(), port), 3*time.Second)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "нет соединения: " + err.Error()})
		return
	}
	_ = conn.Close()
	writeJSON(w, 200, map[string]any{"ok": true, "message": "порт отвечает за " + time.Since(start).Round(time.Millisecond).String()})
}

func (a *App) handleNginxForeign(w http.ResponseWriter, _ *http.Request) {
	type item struct {
		nginx.Foreign
		Blocked string `json:"blocked,omitempty"` // почему нельзя взять под управление
	}
	out := []item{}
	for _, f := range a.Nginx.ForeignSites() {
		it := item{Foreign: f}
		if err := a.Nginx.Adoptable(f); err != nil {
			it.Blocked = err.Error()
		} else if len(f.Domains()) == 0 {
			it.Blocked = "в server_name нет обычного доменного имени"
		}
		out = append(out, it)
	}
	writeJSON(w, 200, out)
}

// handleNginxAdopt переносит чужой конфиг в сайт панели в режиме «ручной конфиг».
func (a *App) handleNginxAdopt(w http.ResponseWriter, r *http.Request) {
	var in struct{ Path string }
	if !decode(w, r, &in) {
		return
	}
	f, ok := a.Nginx.ForeignByPath(in.Path)
	if !ok {
		fail(w, 404, "конфиг не найден")
		return
	}
	if err := a.Nginx.Adoptable(f); err != nil {
		fail(w, 400, err.Error())
		return
	}
	names := f.Domains()
	if len(names) == 0 {
		fail(w, 400, "в server_name нет обычного доменного имени")
		return
	}
	s := store.Site{ID: store.NewID(), Domain: names[0], Aliases: names[1:], Enabled: f.Enabled, RawConfig: f.Content, Created: time.Now()}
	if err := nginx.Validate(&s, a.Cfg.WWWRoot); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.checkSiteRefs(&s, s.ID); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.Nginx.Adopt(a.nginxNote(r, "взят под управление "+s.Domain, false), s, f); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.Store.Update(func(d *store.Data) error { d.Sites = append(d.Sites, s); return nil }); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.audit(r, "nginx.adopt", s.Domain)
	writeJSON(w, 201, publicSite(s))
}
