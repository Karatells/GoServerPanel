package web

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"goserverpanel/internal/dbx"
)

// Схема всей базы и поиск по ней.

func (a *App) handleDBXSchema(w http.ResponseWriter, r *http.Request) {
	db := r.URL.Query().Get("db")
	if db == "" || a.dbxSystem(w, r, db) {
		if db == "" {
			fail(w, 400, "выберите базу")
		}
		return
	}
	ctx, cancel := a.dbxCtx(r)
	defer cancel()
	l, err := a.dbx(r).Schema(ctx, r.PathValue("c"), db)
	reply(w, l, err)
}

// handleDBXSearch отдаёт находки по мере работы (NDJSON). Поиск прекращается, когда страница закрывает соединение.
func (a *App) handleDBXSearch(w http.ResponseWriter, r *http.Request) {
	var in dbx.Search
	if !decode(w, r, &in) || a.dbxSystem(w, r, in.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	enc, fl, started := json.NewEncoder(w), http.NewResponseController(w), false
	enc.SetEscapeHTML(false)
	err := a.dbx(r).Search(ctx, r.PathValue("c"), in, func(h dbx.Hit) error {
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-Accel-Buffering", "no")
		}
		if err := enc.Encode(h); err != nil {
			return err
		}
		return fl.Flush()
	})
	if err != nil && !started {
		dbxFail(w, err)
	} else if err != nil {
		_ = enc.Encode(dbx.Hit{T: "fail", Error: dbx.ErrText(err)})
	}
}
