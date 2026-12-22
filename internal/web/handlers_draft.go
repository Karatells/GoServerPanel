package web

import (
	"net/http"
	"strconv"
	"strings"

	"goserverpanel/internal/nginx"
	"goserverpanel/internal/store"
)

func (a *App) handleDraftGet(w http.ResponseWriter, _ *http.Request) {
	diff, conflicts := a.Nginx.DraftDiff()
	writeJSON(w, 200, map[string]any{"files": a.Nginx.Draft().Files, "diff": diff, "conflicts": conflicts})
}

func (a *App) handleDraftPut(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Content string }
	if !decode(w, r, &in) {
		return
	}
	if err := a.Nginx.DraftPut(a.userFrom(r).Username, in.Name, in.Content); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"files": len(a.Nginx.Draft().Files)})
}

func (a *App) handleDraftDelete(w http.ResponseWriter, r *http.Request) {
	if err := a.Nginx.DraftDrop(r.URL.Query().Get("name")); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleDraftApply(w http.ResponseWriter, r *http.Request) {
	check := r.URL.Query().Get("check") == "1"
	d := a.Nginx.Draft()
	names := []string{}
	for _, f := range d.Files {
		names = append(names, f.Name)
		// пароль спрашивают и здесь: черновик мог составить кто угодно с сессией
		old, _ := a.Nginx.ReadConf(f.Name, false)
		if !check && !a.guardDangerous(w, r, old, f.Content) {
			return
		}
	}
	out, err := a.Nginx.ApplyDraft(a.nginxNote(r, "черновик: "+strings.Join(names, ", "), true), check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !check {
		a.audit(r, "nginx.draft", strings.Join(names, ", "))
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out, "pending": a.Nginx.PendingChange() != nil})
}

func (a *App) handleNginxCompare(w http.ResponseWriter, r *http.Request) {
	from, err1 := strconv.Atoi(r.URL.Query().Get("from"))
	to, err2 := strconv.Atoi(r.URL.Query().Get("to"))
	if err1 != nil || err2 != nil {
		fail(w, 400, "укажите номера версий")
		return
	}
	d, err := a.Nginx.Compare(from, to)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"files": d})
}

func (a *App) handleNginxRestoreFile(w http.ResponseWriter, r *http.Request) {
	id, ok := revID(w, r)
	if !ok {
		return
	}
	var in struct{ Path string }
	if !decode(w, r, &in) {
		return
	}
	if err := a.Nginx.RestoreFile(a.nginxNote(r, in.Path+" из версии "+strconv.Itoa(id), true), id, in.Path); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.restore", strconv.Itoa(id)+" "+in.Path)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleNginxOverview(w http.ResponseWriter, r *http.Request) {
	if !a.Nginx.Installed() {
		writeJSON(w, 200, map[string]any{"installed": false})
		return
	}
	test, err := a.Nginx.Test(r.Context())
	writeJSON(w, 200, map[string]any{
		"installed": true, "capabilities": a.Nginx.Capabilities(r.Context()), "ok": err == nil, "test": test,
		"status": nginx.Status(r.Context()), "status_enabled": a.global().Status, "errors": a.Nginx.ErrorLog(30),
		"draft": len(a.Nginx.Draft().Files), "sites": a.siteCount(),
	})
}

func (a *App) handleNginxEffective(w http.ResponseWriter, r *http.Request) {
	out, err := a.Nginx.Effective(r.Context())
	if err != nil {
		fail(w, 400, out)
		return
	}
	writeJSON(w, 200, map[string]any{"content": out})
}

func (a *App) siteCount() (n int) {
	a.Store.View(func(d *store.Data) { n = len(d.Sites) })
	return n
}
