package web

import (
	"net/http"
	"strconv"
	"strings"

	"goserverpanel/internal/nginx"
	"goserverpanel/internal/system"
)

// ---------- процессы ----------

func (a *App) handleProcesses(w http.ResponseWriter, r *http.Request) {
	l, err := a.procMon.List()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, l)
}

func pidOf(w http.ResponseWriter, r *http.Request) (int, bool) {
	pid, err := strconv.Atoi(r.PathValue("pid"))
	if err != nil || pid <= 0 {
		fail(w, 400, "некорректный PID")
		return 0, false
	}
	return pid, true
}

func (a *App) handleProcSignal(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidOf(w, r)
	if !ok {
		return
	}
	var in struct{ Signal string }
	if !decode(w, r, &in) {
		return
	}
	if err := system.Signal(pid, in.Signal); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "process.signal", strconv.Itoa(pid)+" "+strings.ToUpper(in.Signal))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleProcNice(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidOf(w, r)
	if !ok {
		return
	}
	var in struct{ Nice int }
	if !decode(w, r, &in) {
		return
	}
	if err := system.Renice(pid, in.Nice); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "process.nice", strconv.Itoa(pid)+" "+strconv.Itoa(in.Nice))
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- файлы конфигурации nginx ----------

func (a *App) handleNginxFiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"files": a.Nginx.ListConf(), "installed": a.Nginx.Installed()})
}

func (a *App) handleNginxFileGet(w http.ResponseWriter, r *http.Request) {
	c, err := a.Nginx.ReadConf(r.URL.Query().Get("name"), r.URL.Query().Get("backup") == "1")
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"content": c})
}

func (a *App) handleNginxFilePut(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string
		Content string
		Check   bool
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := a.Nginx.WriteConf(r.Context(), in.Name, in.Content, in.Check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !in.Check {
		a.audit(r, "nginx.file", in.Name)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out})
}

func (a *App) handleNginxFileDelete(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if err := a.Nginx.DeleteConf(r.Context(), name); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.file.delete", name)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- основные настройки nginx.conf ----------

func (a *App) handleNginxSettingsGet(w http.ResponseWriter, r *http.Request) {
	c, err := a.Nginx.ReadConf("nginx.conf", false)
	if err != nil {
		fail(w, 400, "nginx.conf: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"values": nginx.ReadSettings(c)})
}

func (a *App) handleNginxSettingsPut(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Values map[string]string
		Check  bool
	}
	if !decode(w, r, &in) {
		return
	}
	c, err := a.Nginx.ReadConf("nginx.conf", false)
	if err != nil {
		fail(w, 400, "nginx.conf: "+err.Error())
		return
	}
	nc, err := nginx.ApplySettings(c, in.Values)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	out, err := a.Nginx.WriteConf(r.Context(), "nginx.conf", nc, in.Check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !in.Check {
		a.audit(r, "nginx.settings", "")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out})
}
