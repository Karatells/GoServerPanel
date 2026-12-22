package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goserverpanel/internal/auth"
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

type procRequest struct {
	Targets  []system.Target `json:"targets"`
	Signal   string          `json:"signal"`
	Nice     int             `json:"nice"`
	Password string          `json:"password"`
	TOTP     string          `json:"totp"`
}

type procResult struct {
	PID   int    `json:"pid"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

const elevateFor = 5 * time.Minute

// elevate проверяет повторный ввод пароля для действий над критичными процессами.
// Подтверждение действует пять минут для этого пользователя и адреса.
func (a *App) elevate(w http.ResponseWriter, r *http.Request, password, totp string) bool {
	u := a.userFrom(r)
	ip := clientIP(r)
	key := u.ID + "|" + ip + "|" + u.PassHash
	a.mu.Lock()
	until := a.elevated[key]
	a.mu.Unlock()
	if time.Now().Before(until) {
		return true
	}
	need := func(msg string) bool {
		writeJSON(w, 403, map[string]any{"error": msg, "need_password": true, "need_totp": u.TOTPEnabled})
		return false
	}
	if password == "" {
		return need("действие над системным процессом: подтвердите паролем")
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
		if action == "process.nice" {
			what = "nice " + strconv.Itoa(in.Nice)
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
	out, err := a.Nginx.EditConf(r.Context(), "nginx.conf", func(c string) (string, error) {
		return nginx.ApplySettings(c, in.Values)
	}, in.Check)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !in.Check {
		a.audit(r, "nginx.settings", "")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "output": out})
}
