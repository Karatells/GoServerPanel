package web

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"goserverpanel/internal/nginx"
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
	writeJSON(w, 200, a.Nginx.ForeignSites())
}
