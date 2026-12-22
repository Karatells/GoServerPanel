package web

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"goserverpanel/internal/auth"
	"goserverpanel/internal/nginx"
	"goserverpanel/internal/system"
)

// ---------- процессы ----------

func (a *App) handleProcesses(w http.ResponseWriter, r *http.Request) {
	l, err := a.procMon.List(r.URL.Query().Get("ports") == "1")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, l)
}

type procRequest struct {
	Targets  []system.Target `json:"targets"`
	Signal   string          `json:"signal"`
	Nice     int             `json:"nice"`
	Class    int             `json:"class"`
	Level    int             `json:"level"`
	CPUs     []int           `json:"cpus"`
	Password string          `json:"password"`
	TOTP     string          `json:"totp"`
}

type procResult struct {
	PID   int    `json:"pid"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

const elevateFor = 5 * time.Minute

func procTarget(w http.ResponseWriter, r *http.Request) (system.Target, bool) {
	pid, err1 := strconv.Atoi(r.PathValue("pid"))
	start, err2 := strconv.ParseUint(r.URL.Query().Get("start"), 10, 64)
	if err1 != nil || err2 != nil || pid <= 0 {
		fail(w, 400, "некорректный PID")
		return system.Target{}, false
	}
	return system.Target{PID: pid, Start: start}, true
}

func (a *App) handleProcDetail(w http.ResponseWriter, r *http.Request) {
	t, ok := procTarget(w, r)
	if !ok {
		return
	}
	d, err := a.procMon.Details(t, false)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, d)
}

// handleProcReveal — та же карточка без скрытия секретов, только после пароля.
func (a *App) handleProcReveal(w http.ResponseWriter, r *http.Request) {
	t, ok := procTarget(w, r)
	if !ok {
		return
	}
	var in procRequest
	if !decode(w, r, &in) || !a.elevate(w, r, in.Password, in.TOTP) {
		return
	}
	d, err := a.procMon.Details(t, true)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	a.audit(r, "process.reveal", fmt.Sprintf("%d %s", t.PID, d.Name))
	writeJSON(w, 200, d)
}

// handleProcJournal — последние строки журнала службы процесса.
func (a *App) handleProcJournal(w http.ResponseWriter, r *http.Request) {
	t, ok := procTarget(w, r)
	if !ok {
		return
	}
	d, err := a.procMon.Details(t, false)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if d.Unit == "" || !unitNameRe.MatchString(d.Unit) {
		writeJSON(w, 200, map[string]any{"log": ""})
		return
	}
	out, err := a.Run.Query(r.Context(), "journalctl", "-u", d.Unit+".service", "-n", "200", "--no-pager", "-o", "short-iso")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"log": system.MaskSecrets(out)})
}

var unitNameRe = regexp.MustCompile(`^[A-Za-z0-9@_.\\:-]{1,128}$`)

// elevate проверяет повторный ввод пароля для действий над критичными процессами.
// Подтверждение действует пять минут для этого пользователя и адреса.
func (a *App) elevate(w http.ResponseWriter, r *http.Request, password, totp string) bool {
	u := a.userFrom(r)
	ip := clientIP(r)
	key := u.ID + "|" + ip + "|" + u.PassHash
	if a.elevated5(r) {
		return true
	}
	need := func(msg string) bool {
		writeJSON(w, 403, map[string]any{"error": msg, "need_password": true, "need_totp": u.TOTPEnabled})
		return false
	}
	if password == "" {
		return need("подтвердите действие паролем")
	}
	if !a.attemptAllowed(ip) {
		fail(w, 429, "слишком много попыток, повторите позже")
		return false
	}
	if !auth.VerifyPassword(password, u.PassHash) || (u.TOTPEnabled && !auth.VerifyTOTP(u.TOTPSecret, totp, time.Now())) {
		a.audit(r, "process.denied", "")
		return need("неверный пароль или код 2FA")
	}
	a.clearFails(ip)
	a.mu.Lock()
	if a.elevated == nil {
		a.elevated = map[string]time.Time{}
	}
	a.elevated[key] = time.Now().Add(elevateFor)
	a.mu.Unlock()
	return true
}

// elevated5 — пароль уже подтверждали в последние пять минут.
func (a *App) elevated5(r *http.Request) bool {
	u := a.userFrom(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.elevated[u.ID+"|"+clientIP(r)+"|"+u.PassHash])
}

// procAction выполняет действие над каждой целью; критичные процессы требуют пароля.
func (a *App) procAction(w http.ResponseWriter, r *http.Request, action string, do func(procRequest, system.Target) error) {
	var in procRequest
	if !decode(w, r, &in) {
		return
	}
	if len(in.Targets) == 0 || len(in.Targets) > 100 {
		fail(w, 400, "выберите от 1 до 100 процессов")
		return
	}
	names := map[int]string{}
	danger := false
	for _, t := range in.Targets {
		name, guard, _ := system.Inspect(t)
		names[t.PID] = name
		danger = danger || guard == "danger"
	}
	if danger && !a.elevate(w, r, in.Password, in.TOTP) {
		return
	}
	results := []procResult{}
	for _, t := range in.Targets {
		res := procResult{PID: t.PID, OK: true}
		if err := do(in, t); err != nil {
			res.OK, res.Error = false, err.Error()
		}
		outcome := "ok"
		if !res.OK {
			outcome = res.Error
		}
		what := strings.ToUpper(in.Signal)
		switch action {
		case "process.nice":
			what = "nice " + strconv.Itoa(in.Nice)
		case "process.ionice":
			what = fmt.Sprintf("ionice %d/%d", in.Class, in.Level)
		case "process.affinity":
			what = fmt.Sprint("ядра ", in.CPUs)
		}
		a.audit(r, action, fmt.Sprintf("%d %s %s: %s", t.PID, names[t.PID], what, outcome))
		results = append(results, res)
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

func (a *App) handleProcSignal(w http.ResponseWriter, r *http.Request) {
	a.procAction(w, r, "process.signal", func(in procRequest, t system.Target) error { return system.Signal(t, in.Signal) })
}

func (a *App) handleProcNice(w http.ResponseWriter, r *http.Request) {
	a.procAction(w, r, "process.nice", func(in procRequest, t system.Target) error { return system.Renice(t, in.Nice) })
}

func (a *App) handleProcIONice(w http.ResponseWriter, r *http.Request) {
	a.procAction(w, r, "process.ionice", func(in procRequest, t system.Target) error { return system.IONice(t, in.Class, in.Level) })
}

func (a *App) handleProcAffinity(w http.ResponseWriter, r *http.Request) {
	a.procAction(w, r, "process.affinity", func(in procRequest, t system.Target) error { return system.SetAffinity(t, in.CPUs) })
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
	old, _ := a.Nginx.ReadConf(in.Name, false)
	if !in.Check && !a.guardDangerous(w, r, old, in.Content) {
		return
	}
	out, err := a.Nginx.WriteConf(a.nginxNote(r, "файл "+in.Name, true), in.Name, in.Content, in.Check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !in.Check {
		a.audit(r, "nginx.file", in.Name)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out, "pending": a.Nginx.PendingChange()})
}

func (a *App) handleNginxFileDelete(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if err := a.Nginx.DeleteConf(a.nginxNote(r, "удалён "+name, true), name); err != nil {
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
	writeJSON(w, 200, map[string]any{"values": nginx.ReadSettings(c), "fields": nginx.Registry, "presets": nginx.Presets,
		"external": a.Nginx.External(), "cpus": runtime.NumCPU()})
}

func (a *App) handleNginxSettingsPut(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Values map[string]string
		Check  bool
		Draft  bool
	}
	if !decode(w, r, &in) {
		return
	}
	diff := []nginx.DiffLine{}
	if in.Draft {
		cur, err := a.Nginx.DraftContent("nginx.conf")
		if err == nil {
			cur, err = nginx.ApplySettings(cur, in.Values)
		}
		if err == nil {
			err = a.Nginx.DraftPut(a.userFrom(r).Username, "nginx.conf", cur)
		}
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	out, err := a.Nginx.EditConf(a.nginxNote(r, "общие настройки", true), "nginx.conf", func(c string) (string, error) {
		next, err := nginx.ApplySettings(c, in.Values)
		if err == nil {
			diff = append(diff, nginx.Diff(c, next)...)
		}
		return next, err
	}, in.Check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !in.Check {
		a.audit(r, "nginx.settings", "")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out, "diff": diff, "pending": a.Nginx.PendingChange()})
}

// ---------- история конфигурации ----------

func (a *App) nginxNote(r *http.Request, what string, confirm bool) context.Context {
	return nginx.WithNote(r.Context(), a.userFrom(r).Username, what, confirm)
}

func (a *App) handleNginxHistory(w http.ResponseWriter, r *http.Request) {
	a.Nginx.Snapshot()
	writeJSON(w, 200, map[string]any{"revisions": a.Nginx.Revisions(), "pending": a.Nginx.PendingChange()})
}

func revID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		fail(w, 400, "некорректный номер версии")
		return 0, false
	}
	return id, true
}

func (a *App) handleNginxDiff(w http.ResponseWriter, r *http.Request) {
	id, ok := revID(w, r)
	if !ok {
		return
	}
	d, err := a.Nginx.RevisionDiff(id, r.URL.Query().Get("current") == "1")
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"files": d})
}

func (a *App) handleNginxRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := revID(w, r)
	if !ok {
		return
	}
	if err := a.Nginx.Restore(a.nginxNote(r, "возврат к версии "+strconv.Itoa(id), true), id); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.restore", strconv.Itoa(id))
	writeJSON(w, 200, map[string]any{"ok": true, "pending": a.Nginx.PendingChange()})
}

func (a *App) handleNginxPending(w http.ResponseWriter, r *http.Request) {
	p := a.Nginx.PendingChange()
	left := 0
	if p != nil {
		left = int(time.Until(p.Deadline).Seconds())
	}
	writeJSON(w, 200, map[string]any{"pending": p, "seconds": max(left, 0)})
}

func (a *App) handleNginxConfirm(w http.ResponseWriter, r *http.Request) {
	if err := a.Nginx.Confirm(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.confirm", "")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleNginxRevert(w http.ResponseWriter, r *http.Request) {
	if err := a.Nginx.Revert(r.Context(), "отменено пользователем"); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.revert", "")
	writeJSON(w, 200, map[string]any{"ok": true})
}
