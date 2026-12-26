package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"goserverpanel/internal/dbx"
	"goserverpanel/internal/store"
)

// SQL-редактор. Он равен доступу к серверу (COPY … PROGRAM, INTO OUTFILE), поэтому открытие сеанса требует пароля, как терминал.

func (a *App) handleDBXNames(w http.ResponseWriter, r *http.Request) {
	db := r.URL.Query().Get("db")
	if a.dbxSystem(w, r, db) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	l, err := a.dbx(r).Names(ctx, r.PathValue("c"), db)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, l)
}

func (a *App) handleDBXSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DB string `json:"db"`
	}
	if !decode(w, r, &in) || !a.dbxWrite(w) || a.needElevate(w, r, "SQL-редактор: подтвердите паролем") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	s, err := a.dbx(r).OpenSession(ctx, r.PathValue("c"), in.DB, a.userFrom(r).ID)
	if err != nil {
		dbxFail(w, err)
		return
	}
	a.audit(r, "db.sql", s.Engine+"/"+in.DB+": открыт сеанс")
	writeJSON(w, 200, map[string]string{"id": s.ID})
}

func (a *App) dbxSession(w http.ResponseWriter, r *http.Request) *dbx.Session {
	s, err := a.dbx(r).SessionOf(r.PathValue("c"), r.PathValue("id"), a.userFrom(r).ID)
	if err != nil {
		writeJSON(w, 410, map[string]any{"error": err.Error(), "closed": true})
		return nil
	}
	return s
}

func (a *App) handleDBXSessionClose(w http.ResponseWriter, r *http.Request) {
	if s := a.dbxSession(w, r); s != nil {
		a.dbx(r).CloseSession(s)
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}

func (a *App) handleDBXStop(w http.ResponseWriter, r *http.Request) {
	if s := a.dbxSession(w, r); s != nil {
		a.dbx(r).Stop(s)
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}

// handleDBXRun отдаёт результаты построчно (NDJSON). Если сначала нужен ответ человека, вместо них приходит {"ask": …}.
func (a *App) handleDBXRun(w http.ResponseWriter, r *http.Request) {
	var in dbx.Script
	if !decodeBody(w, http.MaxBytesReader(w, r.Body, 8<<20), &in) || !a.dbxWrite(w) {
		return
	}
	s := a.dbxSession(w, r)
	if s == nil {
		return
	}
	list, ask, err := s.Prepare(in)
	if err != nil {
		dbxFail(w, err)
		return
	}
	if ask != nil {
		writeJSON(w, 200, map[string]any{"ask": ask})
		return
	}
	a.audit(r, "db.sql", fmt.Sprintf("%s: запросов %d (%s)", s.Engine, len(list), dbx.Verbs(list)))
	enc, fl := json.NewEncoder(w), http.NewResponseController(w)
	enc.SetEscapeHTML(false)
	started := false
	last := time.Time{}
	err = s.Run(r.Context(), list, in, func(e *dbx.Event) error {
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-Accel-Buffering", "no")
		}
		if err := enc.Encode(e); err != nil {
			return err
		}
		if e.T != "start" && time.Since(last) > 50*time.Millisecond || e.T == "start" && time.Since(last) > time.Second {
			last = time.Now()
			return fl.Flush()
		}
		return nil
	})
	if err != nil && !started {
		if errors.Is(err, dbx.ErrNoSession) {
			writeJSON(w, 410, map[string]any{"error": err.Error(), "closed": true})
			return
		}
		dbxFail(w, err)
	}
}

// ---------- закладки ----------

const maxDBQueries = 300

func (a *App) handleDBXQueries(w http.ResponseWriter, r *http.Request) {
	out := []store.DBQuery{}
	a.Store.View(func(d *store.Data) {
		for _, q := range d.DB.Queries {
			if q.Engine == r.PathValue("c") {
				out = append(out, q)
			}
		}
	})
	writeJSON(w, 200, out)
}

func (a *App) handleDBXQuerySave(w http.ResponseWriter, r *http.Request) {
	var in store.DBQuery
	if !decode(w, r, &in) {
		return
	}
	in.Name, in.Engine = strings.TrimSpace(in.Name), r.PathValue("c")
	switch {
	case in.Engine != dbx.MySQL && in.Engine != dbx.Postgres:
		fail(w, 400, "неизвестная СУБД")
		return
	case in.Name == "" || len([]rune(in.Name)) > 100:
		fail(w, 400, "название закладки: от 1 до 100 знаков")
		return
	case strings.TrimSpace(in.SQL) == "" || len(in.SQL) > 64<<10:
		fail(w, 400, "запрос пустой или длиннее 64 КБ")
		return
	}
	in.User, in.Time = a.userFrom(r).Username, time.Now()
	err := a.Store.Update(func(d *store.Data) error {
		for i := range d.DB.Queries {
			if in.ID != "" && d.DB.Queries[i].ID == in.ID && d.DB.Queries[i].Engine == in.Engine {
				d.DB.Queries[i] = in
				return nil
			}
		}
		if len(d.DB.Queries) >= maxDBQueries {
			return fmt.Errorf("закладок уже %d: удалите ненужные", maxDBQueries)
		}
		in.ID = store.NewID()
		d.DB.Queries = append(d.DB.Queries, in)
		return nil
	})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, in)
}

func (a *App) handleDBXQueryDelete(w http.ResponseWriter, r *http.Request) {
	_ = a.Store.Update(func(d *store.Data) error {
		keep := d.DB.Queries[:0:0]
		for _, q := range d.DB.Queries {
			if q.ID != r.PathValue("id") || q.Engine != r.PathValue("c") {
				keep = append(keep, q)
			}
		}
		d.DB.Queries = keep
		return nil
	})
	writeJSON(w, 200, map[string]any{"ok": true})
}
