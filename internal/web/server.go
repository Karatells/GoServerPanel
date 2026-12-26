// Package web: HTTP-роутер, middleware (IP-фильтр, аутентификация, CSRF, заголовки), API-контроллеры.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"goserverpanel/internal/auth"
	"goserverpanel/internal/config"
	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/execx"
	"goserverpanel/internal/files"
	"goserverpanel/internal/jobs"
	"goserverpanel/internal/nginx"
	"goserverpanel/internal/php"
	"goserverpanel/internal/pki"
	"goserverpanel/internal/store"
	"goserverpanel/internal/system"
	"goserverpanel/internal/update"
	"goserverpanel/internal/ws"
	"goserverpanel/ui"
)

type App struct {
	Cfg     *config.Config
	Store   *store.Store
	Run     *execx.Runner
	Jobs    *jobs.Manager
	Nginx   *nginx.Manager
	PHP     *php.Manager
	DB      *databases.Manager
	DBX     *dbx.Manager
	Imports *files.Manager // файлы, присланные для загрузки в базу
	PKI     *pki.PKI
	Mon     *system.Monitor
	procMon *system.ProcMonitor
	Files   *files.Manager
	Upd     *update.Updater
	UI      fs.FS

	cidrs []*net.IPNet

	mu        sync.Mutex
	attempts  map[string]*attempt
	termToken map[string]termGrant
	elevated  map[string]time.Time // подтверждения паролем для опасных действий
	bundles   map[string]bundle    // одноразовые ссылки на скачивание архивом
	exports   map[string]*exportJob

	connMu sync.Mutex
	conns  map[string]*dbConn // открытые удалённые серверы
}

type attempt struct {
	fails int
	until time.Time
}

type termGrant struct {
	userID string
	exp    time.Time
}

type ctxKey struct{}

func New(cfg *config.Config, st *store.Store, ui fs.FS) (*App, error) {
	run := &execx.Runner{DryRun: cfg.DryRun, Log: log.Printf}
	a := &App{
		Cfg: cfg, Store: st, Run: run, Jobs: jobs.New(), UI: ui,
		Nginx:     &nginx.Manager{Cfg: cfg, Run: run, HistoryDir: filepath.Join(cfg.DataDir, "nginx", "history")},
		PHP:       &php.Manager{Cfg: cfg, Run: run, SbinDir: sbinDir(cfg)},
		DB:        &databases.Manager{Run: run, BackupDir: cfg.DataDir + "/backups"},
		DBX:       &dbx.Manager{MySQLSocket: cfg.DBMySQLSocket, MySQLConf: "/root/.my.cnf", MySQLConfDir: cfg.DBMySQLConfDir, PGSocketDir: cfg.DBPostgresDir, PGUser: "postgres", PGOSUser: cfg.DBPostgresUser},
		PKI:       pki.New(cfg.DataDir),
		Mon:       system.NewMonitor(run, []string{"/", cfg.WWWRoot}),
		procMon:   &system.ProcMonitor{},
		Files:     files.New(cfg.FilesRoots),
		Upd:       update.New(cfg.UpdateRepo, cfg.UpdateCheck),
		attempts:  map[string]*attempt{},
		termToken: map[string]termGrant{},
	}
	for _, c := range cfg.AllowCIDRs {
		c = strings.TrimSpace(c)
		if !strings.Contains(c, "/") {
			if strings.Contains(c, ":") {
				c += "/128"
			} else {
				c += "/32"
			}
		}
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("allow_cidrs: %w", err)
		}
		a.cidrs = append(a.cidrs, n)
	}
	a.Nginx.OnRevert = a.undo
	a.Files.TrashDir = filepath.Join(cfg.DataDir, "trash")
	a.Files.UploadDir = filepath.Join(cfg.DataDir, "uploads")
	a.Files.MaxUpload = cfg.FilesMaxUpload
	a.loadRoots()
	imports := filepath.Join(cfg.DataDir, "imports")
	if err := os.MkdirAll(imports, 0o700); err != nil {
		return nil, err
	}
	a.Imports = files.New([]string{imports})
	a.Imports.UploadDir = filepath.Join(cfg.DataDir, "uploads-db")
	a.Imports.MaxUpload = cfg.FilesMaxUpload
	return a, nil
}

// sbinDir — где искать бинарники php-fpm; в dry-run не проверяется.
func sbinDir(cfg *config.Config) string {
	if cfg.DryRun {
		return ""
	}
	return "/usr/sbin"
}

// ---------- helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBody(w, http.MaxBytesReader(w, r.Body, 1<<20), v)
}

func decodeBody(w http.ResponseWriter, body io.Reader, v any) bool {
	if err := json.NewDecoder(body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		fail(w, 400, "некорректный JSON: "+err.Error())
		return false
	}
	return true
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func (a *App) userFrom(r *http.Request) store.User {
	u, _ := r.Context().Value(ctxKey{}).(store.User)
	return u
}

func (a *App) audit(r *http.Request, action, detail string) {
	user := "-"
	if u := a.userFrom(r); u.Username != "" {
		user = u.Username
	}
	if c := connOf(r); c != nil {
		detail = c.name + ": " + detail
	}
	_ = a.Store.Update(func(d *store.Data) error {
		d.Audit = append(d.Audit, store.Audit{Time: time.Now(), User: store.Clip(user, 64), IP: clientIP(r), Action: action, Detail: store.Clip(detail, 500)})
		return nil
	})
}

// ---------- middleware ----------

func (a *App) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec) // ответ уже начат: соединение нужно оборвать, а не завершить как удачное
				}
				log.Printf("panic: %v", rec)
				fail(w, 500, "внутренняя ошибка")
			}
		}()
		if strings.HasPrefix(r.URL.Path, "/gate/") {
			// только nginx с этого же сервера; ограничения IP панели к посетителям сайтов не относятся
			if !isLocal(clientIP(r)) {
				http.NotFound(w, r)
				return
			}
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "same-origin")
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
			next.ServeHTTP(w, r)
			return
		}
		if len(a.cidrs) > 0 {
			ip := net.ParseIP(clientIP(r))
			ok := false
			for _, n := range a.cidrs {
				if ip != nil && n.Contains(ip) {
					ok = true
					break
				}
			}
			if !ok {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

const (
	lvlAny   = 0 // любой вошедший пользователь
	lvlWrite = 1 // чтение — всем, изменения — только admin
	lvlAdmin = 2 // только admin
)

func (a *App) authenticate(r *http.Request) (store.User, auth.Claims, bool, bool) {
	var tok string
	viaCookie := false
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok = strings.TrimPrefix(h, "Bearer ")
	} else if c, err := r.Cookie("gsp_session"); err == nil {
		tok, viaCookie = c.Value, true
	}
	if tok == "" {
		return store.User{}, auth.Claims{}, false, false
	}
	var secret string
	a.Store.View(func(d *store.Data) { secret = d.JWTSecret })
	cl, err := auth.VerifyJWT([]byte(secret), tok)
	if err != nil {
		return store.User{}, cl, false, false
	}
	var rev bool
	a.Store.View(func(d *store.Data) { _, rev = d.Revoked[cl.JTI] })
	if rev {
		return store.User{}, cl, false, false
	}
	var u store.User
	found := false
	a.Store.View(func(d *store.Data) {
		for _, x := range d.Users {
			if x.ID == cl.Sub {
				u, found = x, true
			}
		}
	})
	if found && cl.PF != passFingerprint(u.PassHash) {
		found = false
	}
	return u, cl, found, viaCookie
}

func (a *App) guard(level int, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, ok, viaCookie := a.authenticate(r)
		if !ok {
			fail(w, 401, "требуется вход")
			return
		}
		mut := r.Method != http.MethodGet && r.Method != http.MethodHead
		if mut && viaCookie && r.Header.Get("X-Requested-With") != "gsp" {
			fail(w, 403, "отсутствует CSRF-заголовок")
			return
		}
		if u.Role != "admin" && (level == lvlAdmin || (level == lvlWrite && mut)) {
			fail(w, 403, "недостаточно прав")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	}
}

// ---------- throttle ----------

// attemptAllowed учитывает попытку ДО проверки пароля, иначе параллельные запросы
// обходят лимит. Успешный вход снимает счётчик (clearFails).
func (a *App) attemptAllowed(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	at := a.attempts[ip]
	if at != nil && time.Now().Before(at.until) {
		return false
	}
	if at == nil {
		if len(a.attempts) > 10000 {
			a.attempts = map[string]*attempt{}
		}
		at = &attempt{}
		a.attempts[ip] = at
	}
	if at.fails++; at.fails >= 5 {
		at.until, at.fails = time.Now().Add(5*time.Minute), 0
	}
	return true
}

// refundAttempt возвращает попытку, которая не была неудачной (запрошен код 2FA).
func (a *App) refundAttempt(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	at := a.attempts[ip]
	switch {
	case at == nil:
	case at.fails > 0:
		at.fails--
	default:
		at.until, at.fails = time.Time{}, 4
	}
}

func (a *App) clearFails(ip string) {
	a.mu.Lock()
	delete(a.attempts, ip)
	a.mu.Unlock()
}

// ---------- routing ----------

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	r := func(pattern string, level int, h http.HandlerFunc) { mux.HandleFunc(pattern, a.guard(level, h)) }

	mux.HandleFunc("POST /api/login", a.handleLogin)
	r("POST /api/logout", lvlAny, a.handleLogout)
	r("GET /api/me", lvlAny, a.handleMe)
	r("POST /api/me/password", lvlAny, a.handlePassword)
	r("POST /api/me/2fa/setup", lvlAny, a.handle2FASetup)
	r("POST /api/me/2fa/enable", lvlAny, a.handle2FAEnable)
	r("POST /api/me/2fa/disable", lvlAny, a.handle2FADisable)
	r("GET /api/users", lvlAdmin, a.handleUsers)
	r("POST /api/users", lvlAdmin, a.handleUserCreate)
	r("DELETE /api/users/{id}", lvlAdmin, a.handleUserDelete)
	r("GET /api/audit", lvlAdmin, a.handleAudit)

	r("GET /api/update", lvlAdmin, a.handleUpdateInfo)
	r("POST /api/update/check", lvlAdmin, a.handleUpdateCheck)
	r("POST /api/update/apply", lvlAdmin, a.handleUpdateApply)
	r("POST /api/update/rollback", lvlAdmin, a.handleUpdateRollback)

	r("GET /api/siteusers", lvlAdmin, a.handleSiteUsers)
	r("POST /api/siteusers", lvlAdmin, a.handleSiteUserCreate)
	r("POST /api/siteusers/{id}/password", lvlAdmin, a.handleSiteUserPassword)
	r("DELETE /api/siteusers/{id}", lvlAdmin, a.handleSiteUserDelete)
	mux.HandleFunc("GET /gate/verify", a.gateOnly(a.handleGateVerify))
	mux.HandleFunc("GET /gate/login", a.gateOnly(a.handleGateLoginPage))
	mux.HandleFunc("POST /gate/login", a.gateOnly(a.handleGateLogin))
	mux.HandleFunc("GET /gate/logout", a.gateOnly(a.handleGateLogout))
	r("GET /api/stats", lvlAny, a.handleStats)
	r("GET /api/ws/stats", lvlAny, a.handleStatsWS)
	r("GET /api/services", lvlAny, a.handleServices)
	r("POST /api/services/{name}/{action}", lvlWrite, a.handleServiceAction)
	r("GET /api/jobs/{id}", lvlAny, a.handleJob)
	r("GET /api/jobs/{id}/ws", lvlAny, a.handleJobWS)

	r("GET /api/sites", lvlAny, a.handleSites)
	r("POST /api/sites", lvlWrite, a.handleSiteCreate)
	r("GET /api/sites/{id}", lvlAny, a.handleSiteGet)
	r("PUT /api/sites/{id}", lvlWrite, a.handleSiteUpdate)
	r("DELETE /api/sites/{id}", lvlWrite, a.handleSiteDelete)
	r("GET /api/sites/{id}/config", lvlAny, a.handleSiteConfigGet)
	r("PUT /api/sites/{id}/config", lvlWrite, a.handleSiteConfigPut)
	r("GET /api/sites/{id}/logs", lvlAdmin, a.handleSiteLogs)
	r("GET /api/nginx", lvlAny, a.handleNginxStatus)
	r("POST /api/nginx/install", lvlWrite, a.handleNginxInstall)
	r("POST /api/nginx/test", lvlWrite, a.handleNginxTest)
	r("POST /api/nginx/reload", lvlWrite, a.handleNginxReload)
	r("GET /api/nginx/files", lvlAdmin, a.handleNginxFiles)
	r("GET /api/nginx/file", lvlAdmin, a.handleNginxFileGet)
	r("PUT /api/nginx/file", lvlAdmin, a.handleNginxFilePut)
	r("DELETE /api/nginx/file", lvlAdmin, a.handleNginxFileDelete)
	r("GET /api/nginx/settings", lvlAdmin, a.handleNginxSettingsGet)
	r("PUT /api/nginx/settings", lvlAdmin, a.handleNginxSettingsPut)

	r("GET /api/nginx/foreign", lvlAdmin, a.handleNginxForeign)
	r("POST /api/nginx/foreign/adopt", lvlAdmin, a.handleNginxAdopt)
	r("GET /api/nginx/global", lvlAdmin, a.handleGlobalGet)
	r("PUT /api/nginx/global", lvlAdmin, a.handleGlobalPut)
	r("POST /api/nginx/cache/{name}/purge", lvlAdmin, a.handleCachePurge)
	r("POST /api/nginx/simulate", lvlWrite, a.handleNginxSimulate)
	r("POST /api/nginx/upstream-check", lvlWrite, a.handleUpstreamCheck)
	r("GET /api/nginx/overview", lvlAdmin, a.handleNginxOverview)
	r("GET /api/nginx/effective", lvlAdmin, a.handleNginxEffective)
	r("GET /api/nginx/draft", lvlAdmin, a.handleDraftGet)
	r("PUT /api/nginx/draft", lvlAdmin, a.handleDraftPut)
	r("DELETE /api/nginx/draft", lvlAdmin, a.handleDraftDelete)
	r("POST /api/nginx/draft/apply", lvlAdmin, a.handleDraftApply)
	r("GET /api/nginx/history/compare", lvlAdmin, a.handleNginxCompare)
	r("POST /api/nginx/history/{id}/restore-file", lvlAdmin, a.handleNginxRestoreFile)
	r("GET /api/nginx/history", lvlAdmin, a.handleNginxHistory)
	r("GET /api/nginx/history/{id}/diff", lvlAdmin, a.handleNginxDiff)
	r("POST /api/nginx/history/{id}/restore", lvlAdmin, a.handleNginxRestore)
	r("GET /api/nginx/pending", lvlWrite, a.handleNginxPending)
	r("POST /api/nginx/pending/confirm", lvlWrite, a.handleNginxConfirm)
	r("POST /api/nginx/pending/revert", lvlWrite, a.handleNginxRevert)

	r("GET /api/processes", lvlAdmin, a.handleProcesses)
	r("POST /api/processes/signal", lvlAdmin, a.handleProcSignal)
	r("POST /api/processes/nice", lvlAdmin, a.handleProcNice)
	r("GET /api/processes/ws", lvlAdmin, a.handleProcStream)
	r("POST /api/processes/ionice", lvlAdmin, a.handleProcIONice)
	r("POST /api/processes/affinity", lvlAdmin, a.handleProcAffinity)
	r("GET /api/processes/{pid}", lvlAdmin, a.handleProcDetail)
	r("POST /api/processes/{pid}/reveal", lvlAdmin, a.handleProcReveal)
	r("GET /api/processes/{pid}/journal", lvlAdmin, a.handleProcJournal)

	r("GET /api/php", lvlAny, a.handlePHPVersions)
	r("POST /api/php/{ver}/install", lvlWrite, a.handlePHPInstall)
	r("GET /api/php/{ver}/modules", lvlAny, a.handlePHPModules)
	r("POST /api/php/{ver}/upgrade", lvlWrite, a.handlePHPUpgrade)
	r("POST /api/php/{ver}/modules/{name}/{action}", lvlWrite, a.handlePHPModuleAction)
	r("GET /api/php/{ver}/ini", lvlAny, a.handlePHPIniGet)
	r("PUT /api/php/{ver}/ini", lvlWrite, a.handlePHPIniPut)

	r("GET /api/db", lvlAny, a.handleDBStatus)
	r("GET /api/dbbackups", lvlAdmin, a.onConn(a.handleDBBackups))
	r("GET /api/dbbackups/{file}", lvlAdmin, a.onConn(a.handleDBBackupDownload))
	r("POST /api/db/{engine}/install", lvlWrite, a.handleDBInstall)
	r("GET /api/db/{engine}/databases", lvlAny, a.onConn(a.handleDBList))
	r("POST /api/db/{engine}/databases", lvlWrite, a.onConn(a.handleDBCreate))
	r("DELETE /api/db/{engine}/databases/{name}", lvlWrite, a.onConn(a.handleDBDrop))
	r("POST /api/db/{engine}/databases/{name}/backup", lvlWrite, a.onConn(a.handleDBBackup))
	r("POST /api/db/{engine}/databases/{name}/restore", lvlWrite, a.onConn(a.handleDBRestore))
	r("GET /api/db/{engine}/users", lvlAny, a.onConn(a.handleDBUsers))
	r("POST /api/db/{engine}/users", lvlWrite, a.onConn(a.handleDBUserCreate))
	r("DELETE /api/db/{engine}/users/{name}", lvlWrite, a.onConn(a.handleDBUserDrop))
	r("POST /api/db/{engine}/grant", lvlWrite, a.onConn(a.handleDBGrant))

	r("GET /api/dbservers", lvlAdmin, a.handleDBServers)
	r("GET /api/dbservers/key", lvlAdmin, a.handleDBServerKey)
	r("POST /api/dbservers", lvlAdmin, a.handleDBServerSave)
	r("DELETE /api/dbservers/{id}", lvlAdmin, a.handleDBServerDelete)
	r("GET /api/dbx/{c}/databases", lvlAdmin, a.onConn(a.handleDBXDatabases))
	r("GET /api/dbx/{c}/objects", lvlAdmin, a.onConn(a.handleDBXObjects))
	r("GET /api/dbx/{c}/table", lvlAdmin, a.onConn(a.handleDBXTable))
	r("GET /api/dbx/{c}/definition", lvlAdmin, a.onConn(a.handleDBXDefinition))
	r("POST /api/dbx/{c}/rows", lvlAdmin, a.onConn(a.handleDBXRows))
	r("POST /api/dbx/{c}/count", lvlAdmin, a.onConn(a.handleDBXCount))
	r("POST /api/dbx/{c}/labels", lvlAdmin, a.onConn(a.handleDBXLabels))
	r("GET /api/dbx/{c}/cell", lvlAdmin, a.onConn(a.handleDBXCell))
	r("GET /api/dbx/{c}/lookup", lvlAdmin, a.onConn(a.handleDBXLookup))
	r("POST /api/dbx/{c}/changes", lvlAdmin, a.onConn(a.handleDBXChanges))
	r("POST /api/dbx/{c}/mass", lvlAdmin, a.onConn(a.handleDBXMass))
	r("POST /api/dbx/{c}/ddl", lvlAdmin, a.onConn(a.handleDBXDDL))
	r("GET /api/dbx/{c}/choices", lvlAdmin, a.onConn(a.handleDBXChoices))
	r("GET /api/dbx/{c}/args", lvlAdmin, a.onConn(a.handleDBXArgs))
	r("POST /api/dbx/{c}/rename", lvlAdmin, a.onConn(a.handleDBXRename))
	r("GET /api/dbx/jobs", lvlAdmin, a.handleDBXJobs)
	r("POST /api/dbx/jobs/{id}/cancel", lvlAdmin, a.handleDBXJobCancel)
	r("POST /api/dbx/{c}/export", lvlAdmin, a.onConn(a.handleDBXExport))
	r("GET /api/dbexport/{token}", lvlAdmin, a.handleDBXExportGet)
	r("GET /api/dbexport/{token}/state", lvlAdmin, a.handleDBXExportState)
	r("POST /api/dbupload", lvlAdmin, a.handleUploadStart)
	r("GET /api/dbupload/{id}", lvlAdmin, a.handleUploadState)
	r("PUT /api/dbupload/{id}", lvlAdmin, a.handleUploadChunk)
	r("POST /api/dbupload/{id}/finish", lvlAdmin, a.handleUploadFinish)
	r("DELETE /api/dbupload/{id}", lvlAdmin, a.handleUploadCancel)
	r("POST /api/dbx/{c}/preview", lvlAdmin, a.onConn(a.handleDBXPreview))
	r("POST /api/dbx/{c}/import", lvlAdmin, a.onConn(a.handleDBXImport))
	r("POST /api/dbx/{c}/restore", lvlAdmin, a.onConn(a.handleDBXRestore))
	r("POST /api/dbx/{c}/copy", lvlAdmin, a.onConn(a.handleDBXCopy))
	r("GET /api/dbx/{c}/schedule", lvlAdmin, a.onConn(a.handleDBXSchedule))
	r("PUT /api/dbx/{c}/schedule", lvlAdmin, a.onConn(a.handleDBXScheduleSet))
	r("DELETE /api/dbbackups/{file}", lvlAdmin, a.onConn(a.handleDBBackupDelete))
	r("GET /api/dbx/{c}/accounts", lvlAdmin, a.onConn(a.handleDBXAccounts))
	r("GET /api/dbx/{c}/account", lvlAdmin, a.onConn(a.handleDBXAccount))
	r("POST /api/dbx/{c}/account", lvlAdmin, a.onConn(a.handleDBXAccountOp))
	r("GET /api/dbx/{c}/usage", lvlAdmin, a.onConn(a.handleDBXUsage))
	r("GET /api/dbx/{c}/status", lvlAdmin, a.onConn(a.handleDBXStatus))
	r("GET /api/dbx/{c}/processes", lvlAdmin, a.onConn(a.handleDBXProcesses))
	r("POST /api/dbx/{c}/kill", lvlAdmin, a.onConn(a.handleDBXKill))
	r("GET /api/dbx/{c}/variables", lvlAdmin, a.onConn(a.handleDBXVariables))
	r("PUT /api/dbx/{c}/variables", lvlAdmin, a.onConn(a.handleDBXVariableSet))
	r("GET /api/dbx/{c}/slow", lvlAdmin, a.onConn(a.handleDBXSlow))
	r("DELETE /api/dbx/{c}/slow", lvlAdmin, a.onConn(a.handleDBXSlowReset))
	r("GET /api/dbx/{c}/sizes", lvlAdmin, a.onConn(a.handleDBXSizes))
	r("GET /api/dbx/{c}/names", lvlAdmin, a.onConn(a.handleDBXNames))
	r("GET /api/dbx/{c}/schema", lvlAdmin, a.onConn(a.handleDBXSchema))
	r("POST /api/dbx/{c}/search", lvlAdmin, a.onConn(a.handleDBXSearch))
	r("POST /api/dbx/{c}/sessions", lvlAdmin, a.onConn(a.handleDBXSession))
	r("DELETE /api/dbx/{c}/sessions/{id}", lvlAdmin, a.onConn(a.handleDBXSessionClose))
	r("POST /api/dbx/{c}/sessions/{id}/run", lvlAdmin, a.onConn(a.handleDBXRun))
	r("POST /api/dbx/{c}/sessions/{id}/cancel", lvlAdmin, a.onConn(a.handleDBXStop))
	r("GET /api/dbx/{c}/queries", lvlAdmin, a.onConn(a.handleDBXQueries))
	r("POST /api/dbx/{c}/queries", lvlAdmin, a.onConn(a.handleDBXQuerySave))
	r("DELETE /api/dbx/{c}/queries/{id}", lvlAdmin, a.onConn(a.handleDBXQueryDelete))

	r("GET /api/cms", lvlAny, a.handleCMSCatalog)
	r("POST /api/cms/install", lvlWrite, a.handleCMSInstall)

	r("GET /api/pki", lvlAny, a.handlePKI)
	r("POST /api/pki/cas", lvlWrite, a.handlePKICreateCA)
	r("POST /api/pki/cas/import", lvlWrite, a.handlePKIImportCA)
	r("DELETE /api/pki/cas/{id}", lvlWrite, a.handlePKIDeleteCA)
	r("GET /api/pki/cas/{id}/ca.crt", lvlAny, a.handlePKICACert)
	r("GET /api/pki/cas/{id}/crl", lvlAny, a.handlePKICRL)
	r("POST /api/pki/certs", lvlWrite, a.handlePKIIssue)
	r("POST /api/pki/import", lvlAdmin, a.handlePKIImportCert)
	r("POST /api/pki/client", lvlAdmin, a.handlePKIClient)
	r("POST /api/pki/certs/{serial}/bundle", lvlAdmin, a.handlePKIBundle)
	r("POST /api/elevate", lvlAdmin, a.handleElevate)
	r("GET /api/pki/certs/{serial}/download", lvlAny, a.handlePKICertDownload)
	r("POST /api/pki/certs/{serial}/revoke", lvlWrite, a.handlePKIRevoke)
	r("DELETE /api/pki/certs/{serial}", lvlWrite, a.handlePKIDelete)

	r("POST /api/terminal/token", lvlAdmin, a.handleTerminalToken)
	r("GET /api/terminal/ws", lvlAdmin, a.handleTerminalWS)

	r("GET /api/files", lvlAdmin, a.handleFilesList)
	r("GET /api/files/stat", lvlAdmin, a.handleFilesStat)
	r("GET /api/files/read", lvlAdmin, a.handleFilesRead)
	r("PUT /api/files/write", lvlAdmin, a.handleFilesWrite)
	r("POST /api/files/create", lvlAdmin, a.handleFilesCreate)
	r("POST /api/files/rename", lvlAdmin, a.handleFilesRename)
	r("POST /api/files/op", lvlAdmin, a.handleFilesOp)
	r("GET /api/files/search", lvlAdmin, a.handleFilesSearch)
	r("GET /api/files/thumb", lvlAdmin, a.handleFilesThumb)
	r("PUT /api/files/roots", lvlAdmin, a.handleFilesRoots)
	r("PUT /api/files/favorites", lvlAdmin, a.handleFilesFavorites)
	r("GET /api/files/tail", lvlAdmin, a.handleFilesTail)
	r("GET /api/files/view", lvlAdmin, a.handleFilesView)
	r("POST /api/files/check", lvlAdmin, a.handleFilesCheck)
	r("GET /api/files/archive", lvlAdmin, a.handleArchiveList)
	r("GET /api/files/archive/tools", lvlAdmin, a.handleArchiveTools)
	r("POST /api/files/archive/install", lvlAdmin, a.handleArchiveInstall)
	r("GET /api/files/jobs", lvlAdmin, a.handleFilesJobs)
	r("POST /api/files/jobs/{id}/cancel", lvlAdmin, a.handleFilesJobCancel)
	r("POST /api/files/upload", lvlAdmin, a.handleUploadStart)
	r("GET /api/files/upload/{id}", lvlAdmin, a.handleUploadState)
	r("PUT /api/files/upload/{id}", lvlAdmin, a.handleUploadChunk)
	r("POST /api/files/upload/{id}/finish", lvlAdmin, a.handleUploadFinish)
	r("DELETE /api/files/upload/{id}", lvlAdmin, a.handleUploadCancel)
	r("GET /api/files/download", lvlAdmin, a.handleFilesDownload)
	r("POST /api/files/bundle", lvlAdmin, a.handleBundleCreate)
	r("GET /api/files/bundle/{token}", lvlAdmin, a.handleBundleGet)
	r("GET /api/files/trash", lvlAdmin, a.handleTrashList)
	r("POST /api/files/trash/{id}/restore", lvlAdmin, a.handleTrashRestore)
	r("DELETE /api/files/trash/{id}", lvlAdmin, a.handleTrashPurge)
	r("DELETE /api/files/trash", lvlAdmin, a.handleTrashEmpty)
	r("PUT /api/files/settings", lvlAdmin, a.handleFilesSettings)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "не найдено") })
	mux.HandleFunc("GET /monaco/{ver}/{path...}", ui.Monaco)
	mux.Handle("/", http.FileServer(http.FS(a.UI)))
	return a.secure(mux)
}

// ---------- WebSocket-помощники ----------

// watchClose читает входящие кадры (ответы на ping, закрытие) и вызывает onClose при разрыве.
func watchClose(c *ws.Conn, onClose func()) {
	go func() {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				onClose()
				return
			}
		}
	}()
}

var _ = regexp.MustCompile
