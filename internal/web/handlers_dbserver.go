package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/execx"
	"goserverpanel/internal/store"
)

// Пользователи баз, права и состояние сервера баз.

func (a *App) dbxCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), dbxTimeout)
}

// reply отвечает результатом чтения.
func reply[T any](w http.ResponseWriter, v T, err error) {
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, v)
}

func (a *App) handleDBXAccounts(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	l, err := a.dbx(r).Accounts(ctx, r.PathValue("c"))
	reply(w, l, err)
}

func (a *App) handleDBXAccount(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	q := r.URL.Query()
	v, err := a.dbx(r).Account(ctx, r.PathValue("c"), q.Get("name"), q.Get("host"), q.Get("db"))
	reply(w, v, err)
}

// handleDBXAccountOp показывает команды (plan) или выполняет их.
func (a *App) handleDBXAccountOp(w http.ResponseWriter, r *http.Request) {
	var in struct {
		dbx.AccountOp
		Plan bool `json:"plan"`
		Gen  bool `json:"gen"` // придумать пароль
	}
	if !decode(w, r, &in) || a.needElevate(w, r, "Пользователи баз: подтвердите паролем") {
		return
	}
	pass := ""
	if in.Gen && !in.Plan {
		pass = databases.GeneratePassword()
		in.Pass = pass
	} else if in.Gen {
		in.Pass = "00000000"
	}
	eng := r.PathValue("c")
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	p, err := a.dbx(r).PlanAccount(ctx, eng, in.AccountOp)
	if err != nil {
		dbxFail(w, err)
		return
	}
	if in.Plan {
		writeJSON(w, 200, p)
		return
	}
	if !a.dbxWrite(w) {
		return
	}
	if err := a.dbx(r).ApplyAccount(ctx, eng, p); err != nil {
		dbxFail(w, err)
		return
	}
	a.audit(r, "db.user."+in.Op, eng+"/"+in.Name)
	writeJSON(w, 200, map[string]any{"ok": true, "password": pass})
}

// Файлы, в которых сайты хранят доступ к базе.
var siteConf = map[string]bool{"wp-config.php": true, ".env": true, ".env.local": true, ".env.production": true, "configuration.php": true, "settings.php": true, "settings.local.php": true, "database.php": true, "local.xml": true, "env.php": true, "parameters.yml": true, "parameters.php": true, "dbconn.php": true, ".settings.php": true, "config.php": true, "config.inc.php": true, "db.php": true, "database.yml": true, "appsettings.json": true, "config.json": true, "docker-compose.yml": true}

var skipDirs = map[string]bool{"node_modules": true, "vendor": true, ".git": true, "cache": true, "uploads": true, "wp-includes": true, "wp-admin": true}

// handleDBXUsage ищет имя пользователя базы в настройках сайтов: смена пароля или удаление остановит эти сайты.
func (a *App) handleDBXUsage(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		fail(w, 400, "укажите имя")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	roots := map[string]bool{}
	a.Store.View(func(d *store.Data) {
		for _, s := range d.Sites {
			if s.Root != "" && s.Root != "/" {
				roots[filepath.Clean(s.Root)] = true
			}
		}
	})
	word := regexp.MustCompile(`(^|[^\p{L}\p{N}_])` + regexp.QuoteMeta(name) + `($|[^\p{L}\p{N}_])`)
	files, seen, partial := []string{}, map[string]bool{}, false
	look := func(p string) {
		if seen[p] || len(files) >= 50 {
			return
		}
		seen[p] = true
		if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() || st.Size() > 512<<10 {
			return
		}
		if b, err := os.ReadFile(p); err == nil && word.Match(b) {
			files = append(files, p)
		}
	}
	for root := range roots {
		for n := range siteConf { // настройки часто лежат уровнем выше открытого каталога
			if filepath.Dir(root) != "/" {
				look(filepath.Join(filepath.Dir(root), n))
			}
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				partial = true
				return fs.SkipAll
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if skipDirs[d.Name()] || strings.Count(strings.TrimPrefix(p, root), "/") > 4 {
					return fs.SkipDir
				}
				return nil
			}
			if siteConf[d.Name()] {
				look(p)
			}
			return nil
		})
	}
	writeJSON(w, 200, map[string]any{"files": files, "partial": partial})
}

// ---------- сервер ----------

func (a *App) handleDBXStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	v, err := a.dbx(r).Status(ctx, r.PathValue("c"))
	reply(w, v, err)
}

func (a *App) handleDBXProcesses(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	v, err := a.dbx(r).Processes(ctx, r.PathValue("c"))
	reply(w, v, err)
}

func (a *App) handleDBXKill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID   int64 `json:"id"`
		Conn bool  `json:"conn"`
	}
	if !decode(w, r, &in) || !a.dbxWrite(w) {
		return
	}
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	if err := a.dbx(r).Kill(ctx, r.PathValue("c"), in.ID, in.Conn); err != nil {
		dbxFail(w, err)
		return
	}
	a.audit(r, "db.kill", r.PathValue("c")+"/"+strconv.FormatInt(in.ID, 10))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleDBXVariables(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	v, err := a.dbx(r).Variables(ctx, r.PathValue("c"))
	reply(w, v, err)
}

func (a *App) handleDBXSlow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	v, err := a.dbx(r).Slow(ctx, r.PathValue("c"))
	reply(w, v, err)
}

func (a *App) handleDBXSlowReset(w http.ResponseWriter, r *http.Request) {
	if !a.dbxWrite(w) {
		return
	}
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	reply(w, map[string]any{"ok": true}, a.dbx(r).SlowReset(ctx, r.PathValue("c")))
}

func (a *App) handleDBXSizes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	v, err := a.dbx(r).Sizes(ctx, r.PathValue("c"))
	reply(w, v, err)
}

// aliveWait — сколько ждать ответа сервера после перезапуска.
var aliveWait = 30 * time.Second

type varChange struct {
	Name  string  `json:"name"`
	Value *string `json:"value"`
}

// handleDBXVariableSet меняет переменные сервера. Перезапуск — отдельной задачей с возвратом прежних настроек при неудаче.
func (a *App) handleDBXVariableSet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Set     []varChange `json:"set"`
		Keep    bool        `json:"keep"`
		Restart bool        `json:"restart"`
		Stat    bool        `json:"stat"` // PostgreSQL: после перезапуска включить pg_stat_statements
	}
	if !decode(w, r, &in) || !a.dbxWrite(w) || a.needElevate(w, r, "Настройки сервера баз: подтвердите паролем") {
		return
	}
	eng := r.PathValue("c")
	if len(in.Set) > 20 || len(in.Set) == 0 && !in.Restart && !in.Stat {
		fail(w, 400, "менять нечего")
		return
	}
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	var file string
	var old []byte
	remote := connOf(r) != nil
	if in.Restart || in.Keep && eng == dbx.MySQL || eng == dbx.Postgres && !remote {
		var err error
		if file, err = a.dbx(r).ConfFile(ctx, eng); err != nil {
			dbxFail(w, err)
			return
		}
		if old, err = os.ReadFile(file); err != nil && !os.IsNotExist(err) {
			fail(w, 500, err.Error())
			return
		}
	}
	// Прежние настройки ждут на диске, пока сервер не перезапустится с новыми: перезапуск могут сделать и через неделю.
	good := filepath.Join(a.Cfg.DataDir, "db-"+eng+".conf.good")
	saved, err := os.ReadFile(good)
	if err == nil {
		old = saved
	}
	waiting := err == nil
	names := []string{}
	need := false
	for _, v := range in.Set {
		re, err := a.dbx(r).SetVariable(ctx, eng, v.Name, v.Value, in.Keep)
		if err != nil {
			dbxFail(w, fmt.Errorf("%s: %s", v.Name, dbx.ErrText(err)))
			return
		}
		need = need || re
		names = append(names, v.Name)
	}
	if need && !waiting && !remote {
		if err := os.WriteFile(good, old, 0o600); err != nil {
			fail(w, 500, err.Error())
			return
		}
		waiting = true
	}
	if len(names) > 0 {
		a.audit(r, "db.variables", eng+": "+strings.Join(names, ", "))
	}
	if !in.Restart {
		if in.Stat {
			if err := a.dbx(r).StatExtension(ctx); err != nil {
				dbxFail(w, err)
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true, "restart": need})
		return
	}
	unit, err := a.dbx(r).Unit(ctx, eng)
	if err != nil {
		dbxFail(w, err)
		return
	}
	a.audit(r, "db.restart", unit)
	j := a.Jobs.Start("Перезапуск "+unit, func(ctx context.Context, w io.Writer) error {
		defer os.Remove(good)
		return a.restartDB(eng, unit, file, old, waiting || len(in.Set) > 0, in.Stat)(ctx, w)
	})
	a.jobResp(w, j.ID)
}

// restartDB перезапускает сервер; если он не поднялся, возвращает файл настроек и запускает снова.
func (a *App) restartDB(eng, unit, file string, old []byte, changed, stat bool) func(context.Context, io.Writer) error {
	return func(ctx context.Context, w io.Writer) error {
		restart := func() error {
			fmt.Fprintln(w, "→ systemctl restart", unit)
			if _, err := a.DB.Run.Do(ctx, execx.Opts{Stdout: w, Timeout: 3 * time.Minute}, "systemctl", "restart", unit); err != nil {
				return err
			}
			a.DBX.Drop()
			return a.DBX.Alive(ctx, eng, aliveWait)
		}
		err := restart()
		if err == nil {
			if stat {
				if err := a.DBX.StatExtension(ctx); err != nil {
					return errors.New(dbx.ErrText(err))
				}
			}
			return nil
		}
		if !changed || file == "" {
			return err
		}
		fmt.Fprintln(w, "Сервер не запустился:", dbx.ErrText(err))
		fmt.Fprintln(w, "Возвращаю прежние настройки…")
		if old == nil {
			_ = os.Remove(file)
		} else if e := writeSame(file, old); e != nil {
			return fmt.Errorf("сервер не работает, вернуть %s не удалось: %w", file, e)
		}
		if e := restart(); e != nil {
			return fmt.Errorf("сервер не работает и с прежними настройками: %s", dbx.ErrText(e))
		}
		return errors.New("с новыми настройками сервер не запустился. Прежние возвращены, сервер работает")
	}
}

// writeSame переписывает файл, сохраняя владельца и права.
func writeSame(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
