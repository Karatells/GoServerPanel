package web

import (
	"encoding/json"
	"net/http"

	"goserverpanel/internal/nginx"
	"goserverpanel/internal/store"
)

func (a *App) global() (g store.NginxGlobal) {
	a.Store.View(func(d *store.Data) {
		// копия: срезы хранилища нельзя отдавать на изменение
		b, _ := json.Marshal(d.Nginx)
		_ = json.Unmarshal(b, &g)
	})
	return g
}

func (a *App) handleGlobalGet(w http.ResponseWriter, _ *http.Request) {
	g := a.global()
	usage := map[string]any{}
	for _, c := range g.Caches {
		n, size := a.Nginx.CacheUsage(c.Name)
		usage[c.Name] = map[string]any{"files": n, "size": size}
	}
	writeJSON(w, 200, map[string]any{"config": g, "usage": usage})
}

func (a *App) handleGlobalPut(w http.ResponseWriter, r *http.Request) {
	var g store.NginxGlobal
	if !decode(w, r, &g) {
		return
	}
	if err := nginx.ValidateGlobal(&g); err != nil {
		fail(w, 400, err.Error())
		return
	}
	check := r.URL.Query().Get("check") == "1"
	undo, _ := json.Marshal(map[string]any{"global": a.global()})
	ctx := nginx.WithUndo(a.nginxNote(r, "общие объекты", true), undo)
	if err := a.Nginx.ApplyGlobal(ctx, g, check); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !check {
		if err := a.Store.Update(func(d *store.Data) error { d.Nginx = g; return nil }); err != nil {
			fail(w, 500, err.Error())
			return
		}
		a.audit(r, "nginx.global", "")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "pending": a.Nginx.PendingChange() != nil})
}

func (a *App) handleCachePurge(w http.ResponseWriter, r *http.Request) {
	if err := a.Nginx.PurgeCache(r.PathValue("name")); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.cache.purge", r.PathValue("name"))
	writeJSON(w, 200, map[string]any{"ok": true})
}

// undo возвращает настройки панели после отката неподтверждённого изменения.
func (a *App) undo(data []byte) {
	var g struct {
		Global *store.NginxGlobal `json:"global"`
	}
	if json.Unmarshal(data, &g) == nil && g.Global != nil {
		_ = a.Store.Update(func(d *store.Data) error { d.Nginx = *g.Global; return nil })
		return
	}
	a.undoSite(data)
}
