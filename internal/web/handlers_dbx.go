package web

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
)

const (
	dbxTimeout = 60 * time.Second
	countQuick = 2 * time.Second
)

// Редактор баз: чтение структуры и строк. Всё доступно только admin.

func dbxFail(w http.ResponseWriter, err error) {
	code := 400
	if errors.Is(err, context.DeadlineExceeded) {
		code = 504
	}
	fail(w, code, dbx.ErrText(err))
}

// dbxSystem: в системных базах лежат хеши паролей и права, поэтому нужен пароль. Возвращает true, если ответ уже отправлен.
func (a *App) dbxSystem(w http.ResponseWriter, r *http.Request, db string) bool {
	return databases.IsSystem(db) && a.needElevate(w, r, "Системная база: подтвердите паролем")
}

func dbxRef(r *http.Request) dbx.Ref {
	q := r.URL.Query()
	return dbx.Ref{DB: q.Get("db"), Schema: q.Get("schema"), Name: q.Get("name")}
}

func (a *App) handleDBXDatabases(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	l, err := a.DBX.Databases(ctx, r.PathValue("c"))
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, l)
}

func (a *App) handleDBXObjects(w http.ResponseWriter, r *http.Request) {
	db := r.URL.Query().Get("db")
	if a.dbxSystem(w, r, db) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	l, err := a.DBX.Objects(ctx, r.PathValue("c"), db)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, l)
}

func (a *App) handleDBXTable(w http.ResponseWriter, r *http.Request) {
	ref := dbxRef(r)
	if a.dbxSystem(w, r, ref.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	t, err := a.DBX.Table(ctx, r.PathValue("c"), ref)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, t)
}

func (a *App) handleDBXDefinition(w http.ResponseWriter, r *http.Request) {
	ref := dbxRef(r)
	if a.dbxSystem(w, r, ref.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	s, err := a.DBX.Definition(ctx, r.PathValue("c"), r.URL.Query().Get("type"), r.URL.Query().Get("id"), ref)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"def": s})
}

func (a *App) handleDBXRows(w http.ResponseWriter, r *http.Request) {
	var q dbx.Query
	if !decode(w, r, &q) || a.dbxSystem(w, r, q.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	start := time.Now()
	p, err := a.DBX.Rows(ctx, r.PathValue("c"), q)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, struct {
		*dbx.Page
		MS int64 `json:"ms"`
	}{p, time.Since(start).Milliseconds()})
}

// handleDBXCount: быстрый подсчёт сдаётся через 2 секунды (count = -1), полный считает до минуты.
func (a *App) handleDBXCount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		dbx.Ref
		Filter dbx.Filter `json:"filter"`
		Full   bool       `json:"full"`
	}
	if !decode(w, r, &in) || a.dbxSystem(w, r, in.DB) {
		return
	}
	limit := countQuick
	if in.Full {
		limit = dbxTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	n, err := a.DBX.Count(ctx, r.PathValue("c"), in.Ref, in.Filter)
	if err != nil && !in.Full && errors.Is(err, context.DeadlineExceeded) {
		n, err = -1, nil
	}
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]int64{"count": n})
}

func (a *App) handleDBXLabels(w http.ResponseWriter, r *http.Request) {
	var in struct {
		dbx.Ref
		Col    string   `json:"col"`
		Values []string `json:"values"`
	}
	if !decode(w, r, &in) || a.dbxSystem(w, r, in.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	l, err := a.DBX.Labels(ctx, r.PathValue("c"), in.Ref, in.Col, in.Values)
	if err != nil {
		dbxFail(w, err)
		return
	}
	writeJSON(w, 200, l)
}

// handleDBXCell отдаёт значение целиком: as=text — JSON для чтения, image — картинка, иначе файл.
func (a *App) handleDBXCell(w http.ResponseWriter, r *http.Request) {
	ref, q := dbxRef(r), r.URL.Query()
	if a.dbxSystem(w, r, ref.DB) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbxTimeout)
	defer cancel()
	v, bin, err := a.DBX.Value(ctx, r.PathValue("c"), ref, q.Get("col"), q.Get("key"))
	if err != nil {
		dbxFail(w, err)
		return
	}
	switch q.Get("as") {
	case "text":
		if v == nil {
			writeJSON(w, 200, map[string]any{"text": nil})
			return
		}
		if bin && !utf8.Valid(v) {
			fail(w, 400, "это не текст: скачайте значение файлом")
			return
		}
		writeJSON(w, 200, map[string]any{"text": string(v)})
		return
	case "image":
		t := dbx.ImageType(v)
		if t == "" {
			fail(w, 400, "это не картинка")
			return
		}
		w.Header().Set("Content-Type", t)
	default:
		ext := ".txt"
		if bin {
			ext = ".bin"
			if t := dbx.ImageType(v); t != "" {
				ext = "." + strings.TrimPrefix(t, "image/")
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": ref.Name + "-" + q.Get("col") + ext}))
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(v)))
	_, _ = w.Write(v)
}
