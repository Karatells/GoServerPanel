package web

import (
	"net/http"
	"time"

	"goserverpanel/internal/auth"
	"goserverpanel/internal/terminal"
	"goserverpanel/internal/ws"
)

// ---------- терминал ----------

// handleTerminalToken — «step-up»: для доступа к терминалу нужно повторно подтвердить пароль (и TOTP).
func (a *App) handleTerminalToken(w http.ResponseWriter, r *http.Request) {
	if !a.Cfg.TerminalEnabled {
		fail(w, 403, "терминал отключён в конфигурации")
		return
	}
	ip := clientIP(r)
	if !a.attemptAllowed(ip) {
		fail(w, 429, "слишком много попыток, повторите позже")
		return
	}
	u := a.userFrom(r)
	var in struct{ Password, TOTP string }
	if !decode(w, r, &in) {
		return
	}
	if !auth.VerifyPassword(in.Password, u.PassHash) || (u.TOTPEnabled && !auth.VerifyTOTP(u.TOTPSecret, in.TOTP, time.Now())) {
		a.audit(r, "terminal.denied", "")
		fail(w, 403, "неверный пароль или код 2FA")
		return
	}
	a.clearFails(ip)
	tok := auth.RandomString(32)
	a.mu.Lock()
	now := time.Now()
	for k, g := range a.termToken {
		if now.After(g.exp) {
			delete(a.termToken, k)
		}
	}
	a.termToken[tok] = termGrant{userID: u.ID, exp: now.Add(30 * time.Second)}
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"token": tok})
}

func (a *App) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	if !a.Cfg.TerminalEnabled {
		fail(w, 403, "терминал отключён")
		return
	}
	tok := r.URL.Query().Get("token")
	a.mu.Lock()
	g, ok := a.termToken[tok]
	delete(a.termToken, tok) // одноразовый
	a.mu.Unlock()
	u := a.userFrom(r)
	if !ok || time.Now().After(g.exp) || g.userID != u.ID {
		fail(w, 403, "недействительный токен терминала")
		return
	}
	c, err := ws.Accept(w, r)
	if err != nil {
		return
	}
	defer c.Close()
	a.audit(r, "terminal.open", "")
	err = terminal.Serve(c, a.Cfg.Shell)
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	a.audit(r, "terminal.close", detail)
}
