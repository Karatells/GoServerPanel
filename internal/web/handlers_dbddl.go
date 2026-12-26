package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/jobs"
)

// Изменение структуры. Сначала план, потом то же намерение с отпечатком плана; долгая работа продолжается задачей.

const ddlWait = 12 * time.Second

func (a *App) handleDBXDDL(w http.ResponseWriter, r *http.Request) {
	var in struct {
		dbx.DDL
		Plan   bool   `json:"plan"`
		Print  string `json:"print"`
		Backup bool   `json:"backup"`
	}
	if !decodeBody(w, http.MaxBytesReader(w, r.Body, 4<<20), &in) || a.dbxSystem(w, r, in.DB) || in.To.DB != "" && a.dbxSystem(w, r, in.To.DB) {
		return
	}
	// проверка строк под новое условие выполняет его уже при показе плана
	if in.Op == "check_add" && a.needElevate(w, r, "Своё условие на SQL: подтвердите паролем") {
		return
	}
	eng := r.PathValue("c")
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	p, err := a.dbx(r).PlanDDL(ctx, eng, in.DDL)
	if err != nil {
		dbxFail(w, err)
		return
	}
	if in.Plan {
		writeJSON(w, 200, p)
		return
	}
	if !a.dbxWrite(w) || p.Raw && a.needElevate(w, r, "Код на SQL: подтвердите паролем") {
		return
	}
	if p.Print != in.Print {
		writeJSON(w, 409, map[string]any{"error": dbx.ErrStale.Error(), "stale": true})
		return
	}
	what := in.DB
	if in.Schema != "" && in.Schema != "public" {
		what += "." + in.Schema
	}
	if in.Name != "" {
		what += "." + in.Name
	}
	a.audit(r, "db.ddl", eng+"/"+what+": "+in.Op)
	var res error
	j := a.Jobs.StartKind("db", "Структура "+what, func(ctx context.Context, j *jobs.Job) error {
		if in.Backup && (in.Op == "drop" || in.Op == "truncate" || in.Op == "alter" || in.Op == "options") && in.Name != "" {
			t := in.Name
			if eng == dbx.Postgres {
				t = dbx.Quote(eng, in.Schema) + "." + dbx.Quote(eng, in.Name)
			}
			f, err := a.dbm(r).Backup(ctx, j, eng, in.DB, t)
			if err != nil {
				res = fmt.Errorf("копия не получилась, таблица не изменена: %w", err)
				return res
			}
			fmt.Fprintln(j, "Копия:", f)
		}
		if res = a.dbx(r).RunPlan(ctx, eng, in.DDL, p, j); res != nil {
			return errors.New(dbx.ErrText(res))
		}
		return nil
	})
	a.jobWait(w, r, j, func() { a.ddlFail(w, res) })
}

func (a *App) ddlFail(w http.ResponseWriter, err error) {
	out := map[string]any{"error": dbx.ErrText(err)}
	var pe *dbx.PartialError
	if errors.As(err, &pe) {
		out["done"], out["sql"] = pe.Done, pe.SQL
	}
	if errors.Is(err, dbx.ErrRebuild) {
		out["rebuild"] = true
	}
	writeJSON(w, 400, out)
}

// jobWait: короткая работа отвечает сразу, о долгой возвращается номер задачи. failed отвечает об ошибке.
func (a *App) jobWait(w http.ResponseWriter, r *http.Request, j *jobs.Job, failed func()) {
	_, _, cancel, done := j.Subscribe()
	defer cancel()
	t := time.NewTimer(ddlWait)
	defer t.Stop()
	select {
	case <-done:
		v := j.View()
		if v.Status != "done" {
			failed()
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "output": v.Output})
	case <-t.C:
		a.jobResp(w, j.ID)
	case <-r.Context().Done():
	}
}

func (a *App) handleDBXJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.Jobs.List("db", time.Now().Add(-10*time.Minute)))
}

func (a *App) handleDBXJobCancel(w http.ResponseWriter, r *http.Request) {
	j := a.Jobs.Get(r.PathValue("id"))
	if j == nil || !j.Cancel() {
		fail(w, 404, "задача не найдена")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleDBXChoices(w http.ResponseWriter, r *http.Request) {
	db := r.URL.Query().Get("db")
	if a.dbxSystem(w, r, db) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	c, err := a.dbx(r).Choices(ctx, r.PathValue("c"), db)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, c)
}

func (a *App) handleDBXArgs(w http.ResponseWriter, r *http.Request) {
	ref := dbxRef(r)
	if a.dbxSystem(w, r, ref.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	l, err := a.dbx(r).Args(ctx, r.PathValue("c"), r.URL.Query().Get("type"), r.URL.Query().Get("id"), ref)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, l)
}

// handleDBXRename переименовывает базу PostgreSQL. В MySQL такой команды нет: там делают копию под другим именем.
func (a *App) handleDBXRename(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DB    string `json:"db"`
		To    string `json:"to"`
		Force bool   `json:"force"`
	}
	if !decode(w, r, &in) || !a.dbxWrite(w) {
		return
	}
	if r.PathValue("c") != dbx.Postgres || !databases.ValidName(in.DB) || !databases.ValidName(in.To) {
		fail(w, 400, "эту базу переименовать нельзя")
		return
	}
	if a.needElevate(w, r, "Переименование базы: подтвердите паролем") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	if err := a.dbx(r).RenamePG(ctx, in.DB, in.To, in.Force); err != nil {
		dbxFail(w, err)
		return
	}
	a.audit(r, "db.rename", "postgres/"+in.DB+" → "+in.To)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// dropWithBackup сначала делает копию базы, и только потом удаляет её.
func (a *App) dropWithBackup(w http.ResponseWriter, r *http.Request, eng, name string) {
	a.audit(r, "db.drop", eng+"/"+name+" (с копией)")
	j := a.Jobs.StartKind("db", "Удаление базы "+name, func(ctx context.Context, j *jobs.Job) error {
		f, err := a.dbm(r).Backup(ctx, j, eng, name)
		if err != nil {
			return fmt.Errorf("копия не получилась, база не удалена: %w", err)
		}
		_, _ = io.WriteString(j, "Копия: "+f+"\n")
		a.dbx(r).Release(eng, name)
		return a.dbm(r).DropDatabase(ctx, eng, name)
	})
	a.jobWait(w, r, j, func() { fail(w, 400, j.View().Error) })
}
