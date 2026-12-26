package web

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/jobs"
	"goserverpanel/internal/store"
)

// Обмен: выгрузка потоком, загрузка из файлов, копии баз и расписание.

// ---------- выгрузка ----------

type exportReq struct {
	dbx.Export
	Dump *databases.DumpOpts `json:"dump"` // дамп SQL вместо строк
	Gzip bool                `json:"gzip"`
}

type exportJob struct {
	exportReq
	engine, user string
	exp          time.Time
	taken        bool
	bytes        atomic.Int64
	x            *dbx.Manager
	m            *databases.Manager
	state        string // wait, run, done, failed
	err          string
}

// handleDBXExport запоминает заказ и выдаёт одноразовую ссылку: скачивает сам браузер, файл не проходит через память страницы.
func (a *App) handleDBXExport(w http.ResponseWriter, r *http.Request) {
	var in exportReq
	if !decodeMax(w, r, &in, 8<<20) || a.dbxSystem(w, r, in.DB) || a.dbxOwnSQL(w, r, in.Filter) {
		return
	}
	if in.SQL != "" && a.needElevate(w, r, "Запрос на SQL: подтвердите паролем") {
		return
	}
	eng := r.PathValue("c")
	if eng != dbx.MySQL && eng != dbx.Postgres || in.DB == "" {
		fail(w, 400, "выберите базу")
		return
	}
	if in.Dump != nil && a.Cfg.DryRun {
		fail(w, 400, "dry-run: дамп не создаётся")
		return
	}
	j := &exportJob{exportReq: in, engine: eng, x: a.dbx(r), m: a.dbm(r), user: a.userFrom(r).ID, exp: time.Now().Add(2 * time.Minute), state: "wait"}
	tok := store.NewID() + store.NewID()
	a.mu.Lock()
	if a.exports == nil {
		a.exports = map[string]*exportJob{}
	}
	for k, x := range a.exports {
		if x.state != "run" && time.Now().After(x.exp) {
			delete(a.exports, k)
		}
	}
	a.exports[tok] = j
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"token": tok})
}

func (a *App) export(r *http.Request) *exportJob {
	a.mu.Lock()
	defer a.mu.Unlock()
	if j := a.exports[r.PathValue("token")]; j != nil && j.user == a.userFrom(r).ID {
		return j
	}
	return nil
}

func (a *App) handleDBXExportState(w http.ResponseWriter, r *http.Request) {
	j := a.export(r)
	if j == nil {
		fail(w, 404, "выгрузка не найдена")
		return
	}
	a.mu.Lock()
	st, e := j.state, j.err
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"state": st, "error": e, "bytes": j.bytes.Load()})
}

func (e exportReq) file() string {
	name := e.DB
	if e.SQL != "" {
		name += "-query"
	} else if e.Name != "" {
		name += "." + e.Name
	}
	name = databases.Label(name) + "-" + time.Now().Format("20060102-1504")
	switch {
	case e.Dump != nil:
		name += ".sql"
	case len(e.Tables) > 1 && e.Format != "xlsx":
		return name + ".zip"
	default:
		name += "." + e.Ext()
	}
	if e.Gzip {
		name += ".gz"
	}
	return name
}

// lateWriter ставит заголовки при первой записи: до неё об ошибке ещё можно ответить обычным образом.
type lateWriter struct {
	w     http.ResponseWriter
	j     *exportJob
	begun bool
}

func (l *lateWriter) Write(p []byte) (int, error) {
	if !l.begun {
		l.begun = true
		attachment(l.w, "application/octet-stream", l.j.file())
	}
	n, err := l.w.Write(p)
	l.j.bytes.Add(int64(n))
	return n, err
}

func (a *App) handleDBXExportGet(w http.ResponseWriter, r *http.Request) {
	j := a.export(r)
	a.mu.Lock()
	ok := j != nil && !j.taken && time.Now().Before(j.exp)
	if ok {
		j.taken, j.state = true, "run"
	}
	a.mu.Unlock()
	if !ok {
		fail(w, 404, "ссылка устарела: выгрузите ещё раз")
		return
	}
	a.audit(r, "db.export", j.engine+"/"+strings.TrimSuffix(j.DB+"."+j.Name, "."))
	lw := &lateWriter{w: w, j: j}
	var out io.Writer = lw
	var gz *gzip.Writer
	if j.Gzip && !strings.HasSuffix(j.file(), ".zip") {
		gz = gzip.NewWriter(lw)
		out = gz
	}
	var err error
	if j.Dump != nil {
		err = j.m.Dump(r.Context(), out, io.Discard, j.engine, j.DB, *j.Dump)
	} else {
		err = j.x.Export(r.Context(), j.engine, j.Export, out)
	}
	if err == nil && gz != nil {
		err = gz.Close()
	}
	a.mu.Lock()
	j.state, j.exp = "done", time.Now().Add(2*time.Minute)
	if err != nil {
		j.state, j.err = "failed", dbx.ErrText(err)
		if r.Context().Err() != nil {
			j.err = "скачивание прервано"
		}
	}
	a.mu.Unlock()
	if err != nil {
		if lw.begun { // обрываем соединение: неполный файл не должен выглядеть целым
			panic(http.ErrAbortHandler)
		}
		fail(w, 400, j.err)
		return
	}
	if !lw.begun {
		_, _ = lw.Write(nil)
	}
}

// ---------- загрузка ----------

type source struct {
	From string `json:"from"` // upload, server, backup
	Name string `json:"name"`
}

func (a *App) openSource(r *http.Request, s source) (*dbx.Source, error) {
	var f *os.File
	var err error
	switch s.From {
	case "upload":
		if s.Name == "" || filepath.Base(s.Name) != s.Name {
			return nil, errors.New("некорректное имя файла")
		}
		f, _, err = a.Imports.Open(filepath.Join(a.Imports.Roots()[0], s.Name))
		if err != nil {
			err = errors.New("файл не найден: выберите его ещё раз")
		}
	case "server":
		f, _, err = a.Files.Open(s.Name)
	case "backup":
		var p string
		if p, err = a.dbm(r).BackupPath(s.Name); err == nil {
			f, err = os.Open(p)
		}
	default:
		err = errors.New("выберите файл")
	}
	if err != nil {
		return nil, err
	}
	return dbx.OpenSource(f, filepath.Base(s.Name))
}

func importKind(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csv", ".txt":
		return "csv"
	case ".tsv", ".tab":
		return "tsv"
	case ".json":
		return "json"
	case ".jsonl", ".ndjson":
		return "jsonl"
	case ".sql", ".dump":
		return "sql"
	}
	return ""
}

func (a *App) handleDBXPreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		dbx.ImportRows
		Source source `json:"source"`
	}
	if !decodeMax(w, r, &in, 1<<20) {
		return
	}
	s, err := a.openSource(r, in.Source)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	defer s.Close()
	if in.Format == "" {
		in.Format = importKind(s.Name)
	}
	if in.Format == "json" { // под этим расширением встречаются и списки, и JSON Lines
		in.Format = ""
	}
	out := map[string]any{"name": s.Name, "size": s.Size, "kind": "rows"}
	if in.Format == "sql" {
		head := make([]byte, 4096)
		n, err := io.ReadFull(s, head)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			fail(w, 400, err.Error())
			return
		}
		if strings.HasPrefix(string(head[:n]), "PGDMP") {
			fail(w, 400, "это двоичный дамп pg_dump (custom): сохраните его в обычном виде, pg_restore -f file.sql")
			return
		}
		out["kind"], out["head"] = "sql", strings.ToValidUTF8(string(head[:n]), "·")
		writeJSON(w, 200, out)
		return
	}
	p, err := dbx.PreviewRows(r.PathValue("c"), in.ImportRows, s)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error(), "kind": "rows", "name": s.Name})
		return
	}
	out["preview"] = p
	writeJSON(w, 200, out)
}

// newDB — база, которую надо создать перед загрузкой.
type newDB struct {
	Collation string `json:"collation"`
	Owner     string `json:"owner"`
}

func (a *App) importTarget(w http.ResponseWriter, r *http.Request, db string) bool {
	eng := r.PathValue("c")
	if !a.dbxWrite(w) {
		return false
	}
	if eng != dbx.MySQL && eng != dbx.Postgres || !databases.ValidName(db) {
		fail(w, 400, "в эту базу загружать нельзя")
		return false
	}
	return true
}

func (a *App) handleDBXImport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source source          `json:"source"`
		DB     string          `json:"db"`
		SQL    *dbx.ImportSQL  `json:"sql"`
		Rows   *dbx.ImportRows `json:"rows"`
		New    *newDB          `json:"new"`
		Backup bool            `json:"backup"`
	}
	if !decodeMax(w, r, &in, 4<<20) || !a.importTarget(w, r, in.DB) {
		return
	}
	if (in.SQL == nil) == (in.Rows == nil) {
		fail(w, 400, "выберите, что загружать")
		return
	}
	if (in.SQL != nil || in.Rows.Clear) && a.needElevate(w, r, "Загрузка в базу: подтвердите паролем") {
		return
	}
	s, err := a.openSource(r, in.Source)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	eng := r.PathValue("c")
	what := in.DB
	if in.Rows != nil {
		in.Rows.DB = in.DB
		what += "." + in.Rows.Name
	}
	a.audit(r, "db.import", eng+"/"+what+" ← "+filepath.Base(in.Source.Name))
	j := a.Jobs.StartKind("db", "Загрузка в "+what, func(ctx context.Context, j *jobs.Job) (err error) {
		defer s.Close()
		if in.New != nil {
			if err := a.dbm(r).CreateDatabase(ctx, eng, in.DB, in.New.Collation, in.New.Owner); err != nil {
				return err
			}
			fmt.Fprintln(j, "Создана база", in.DB)
			defer func() {
				if err != nil { // база только что создана нами и осталась недоделанной
					a.dbx(r).Release(eng, in.DB)
					_ = a.dbm(r).DropDatabase(context.WithoutCancel(ctx), eng, in.DB)
				}
			}()
		} else if in.Backup {
			f, err := a.dbm(r).Backup(ctx, j, eng, in.DB)
			if err != nil {
				return fmt.Errorf("копия не получилась, база не изменена: %w", err)
			}
			fmt.Fprintln(j, "Копия:", f)
		}
		progress := func(n int64) {
			j.SetProgress(jobs.Progress{Done: s.Done(), Total: s.Size, Files: int(n)})
		}
		progress(0)
		if in.Rows != nil {
			read, wrote, err := a.dbx(r).LoadRows(ctx, eng, *in.Rows, s, progress)
			if err != nil {
				return errors.New(dbx.ErrText(err) + "\nНи одна строка не загружена.")
			}
			fmt.Fprintf(j, "Прочитано строк: %d, записано: %d\n", read, wrote)
		} else {
			in.SQL.DB = in.DB
			res, err := a.dbx(r).ImportSQL(ctx, eng, *in.SQL, s, j, progress)
			if res != nil {
				fmt.Fprintf(j, "Выполнено команд: %d", res.Done)
				if res.Failed > 0 {
					fmt.Fprintf(j, ", с ошибкой: %d", res.Failed)
				}
				fmt.Fprintln(j)
				if res.Keeper != "" {
					fmt.Fprintf(j, "Процедуры и триггеры работают от имени закрытой учётной записи %s: у неё права только на эту базу.\n", res.Keeper)
				}
			}
			if err != nil {
				t := dbx.ErrText(err)
				if eng == dbx.MySQL && in.New == nil {
					t += "\nКоманды до этой строки уже выполнены: MySQL не умеет отменять изменения структуры."
				} else if !in.SQL.Continue {
					t += "\nБаза не изменена."
				}
				return errors.New(t)
			}
		}
		if in.Source.From == "upload" {
			_ = os.Remove(filepath.Join(a.Imports.Roots()[0], in.Source.Name))
		}
		return nil
	})
	a.jobResp(w, j.ID)
}

// ---------- копии ----------

func (a *App) handleDBBackupDelete(w http.ResponseWriter, r *http.Request) {
	f := r.PathValue("file")
	if err := a.dbm(r).DeleteBackup(f); err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	_ = a.Store.Update(func(d *store.Data) error {
		for i := range d.DB.Schedule {
			if connOf(r) != nil {
				break
			}
			s := &d.DB.Schedule[i]
			s.Files = slices.DeleteFunc(slices.Clone(s.Files), func(x string) bool { return x == f })
		}
		return nil
	})
	a.audit(r, "db.backup.delete", f)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleDBXRestore восстанавливает копию, сделанную панелью.
func (a *App) handleDBXRestore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		File   string `json:"file"`
		DB     string `json:"db"`
		New    *newDB `json:"new"`
		Backup bool   `json:"backup"`
		Clean  bool   `json:"clean"`
	}
	if !decode(w, r, &in) || !a.importTarget(w, r, in.DB) || a.needElevate(w, r, "Восстановление базы: подтвердите паролем") {
		return
	}
	eng := r.PathValue("c")
	p, err := a.dbm(r).BackupPath(in.File)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		fail(w, 404, "копия не найдена")
		return
	}
	a.audit(r, "db.restore", eng+"/"+in.DB+" ← "+in.File)
	j := a.Jobs.StartKind("db", "Восстановление "+in.DB, func(ctx context.Context, j *jobs.Job) (err error) {
		saved := ""
		if in.New != nil {
			if err := a.dbm(r).CreateDatabase(ctx, eng, in.DB, in.New.Collation, in.New.Owner); err != nil {
				return err
			}
			defer func() {
				if err != nil {
					_ = a.dbm(r).DropDatabase(context.WithoutCancel(ctx), eng, in.DB)
				}
			}()
		} else if in.Backup {
			if saved, err = a.dbm(r).Backup(ctx, j, eng, in.DB); err != nil {
				return fmt.Errorf("копия не получилась, база не изменена: %w", err)
			}
			fmt.Fprintln(j, "Копия прежнего состояния:", saved)
		}
		a.dbx(r).Release(eng, in.DB)
		err = a.dbm(r).Restore(ctx, j, eng, in.DB, in.File, in.Clean && in.New == nil, func(f io.Reader) io.Reader {
			return &progressReader{r: f, j: j, total: st.Size()}
		})
		if err != nil && saved != "" && eng == dbx.MySQL {
			err = fmt.Errorf("%w\nБаза осталась в промежуточном состоянии. Прежнее состояние — в копии %s", err, saved)
		}
		return err
	})
	a.jobResp(w, j.ID)
}

type progressReader struct {
	r           io.Reader
	j           *jobs.Job
	done, total int64
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	p.j.SetProgress(jobs.Progress{Done: p.done, Total: p.total})
	return n, err
}

// handleDBXCopy делает копию базы под другим именем.
func (a *App) handleDBXCopy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DB     string `json:"db"`
		To     string `json:"to"`
		Grants bool   `json:"grants"`
	}
	if !decode(w, r, &in) || !a.importTarget(w, r, in.DB) || a.needElevate(w, r, "Копия базы: подтвердите паролем") {
		return
	}
	eng := r.PathValue("c")
	a.audit(r, "db.copy", eng+"/"+in.DB+" → "+in.To)
	j := a.Jobs.StartKind("db", "Копия "+in.DB+" → "+in.To, func(ctx context.Context, j *jobs.Job) error {
		return a.dbm(r).CopyDatabase(ctx, j, eng, in.DB, in.To, in.Grants)
	})
	a.jobResp(w, j.ID)
}

// ---------- расписание ----------

func (a *App) dbSchedule(engine string) []store.DBBackup {
	out := []store.DBBackup{}
	a.Store.View(func(d *store.Data) {
		for _, s := range d.DB.Schedule {
			if engine == "" || s.Engine == engine {
				s.Files = slices.Clone(s.Files)
				out = append(out, s)
			}
		}
	})
	return out
}

func (a *App) handleDBXSchedule(w http.ResponseWriter, r *http.Request) {
	if connOf(r) != nil {
		writeJSON(w, 200, []store.DBBackup{})
		return
	}
	writeJSON(w, 200, a.dbSchedule(r.PathValue("c")))
}

// handleDBXScheduleSet включает, меняет или выключает (every пусто) копии базы по расписанию.
func (a *App) handleDBXScheduleSet(w http.ResponseWriter, r *http.Request) {
	var in store.DBBackup
	if !decode(w, r, &in) || !a.importTarget(w, r, in.DB) {
		return
	}
	if connOf(r) != nil {
		fail(w, 400, "копии по расписанию делаются только для местных серверов")
		return
	}
	in.Engine = r.PathValue("c")
	if in.Every != "" && (in.Every != "day" && in.Every != "week" || in.Day < 0 || in.Day > 6 || in.Hour < 0 || in.Hour > 23 || in.Keep < 1 || in.Keep > 365) {
		fail(w, 400, "некорректное расписание")
		return
	}
	err := a.Store.Update(func(d *store.Data) error {
		i := slices.IndexFunc(d.DB.Schedule, func(s store.DBBackup) bool { return s.Engine == in.Engine && s.DB == in.DB })
		in.Since, in.Last, in.Error, in.Files = time.Now(), time.Time{}, "", nil
		switch {
		case in.Every == "" && i >= 0:
			d.DB.Schedule = slices.Delete(slices.Clone(d.DB.Schedule), i, i+1)
		case in.Every == "":
		case i >= 0:
			in.Files, in.Last, in.Error = d.DB.Schedule[i].Files, d.DB.Schedule[i].Last, d.DB.Schedule[i].Error
			d.DB.Schedule[i] = in
		default:
			d.DB.Schedule = append(d.DB.Schedule, in)
		}
		return nil
	})
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.audit(r, "db.schedule", in.Engine+"/"+in.DB+": "+strOr(in.Every, "выключено"))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func strOr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// MaintainDB делает копии по расписанию и убирает забытые файлы импорта.
func (a *App) MaintainDB(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for i := 0; ; i++ {
		if i%60 == 0 {
			a.cleanImports()
		}
		for _, s := range a.dbSchedule("") {
			if !a.Cfg.DryRun && s.Due(time.Now()) {
				a.runSchedule(ctx, s)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) cleanImports() {
	a.Imports.CleanUploads()
	dir := a.Imports.Roots()[0]
	l, _ := os.ReadDir(dir)
	for _, e := range l {
		if i, err := e.Info(); err == nil && i.Mode().IsRegular() && time.Since(i.ModTime()) > 24*time.Hour {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (a *App) runSchedule(ctx context.Context, s store.DBBackup) {
	j := a.Jobs.StartKind("db", "Копия по расписанию: "+s.DB, func(jctx context.Context, j *jobs.Job) error {
		jctx, stop := context.WithCancel(jctx)
		defer stop()
		defer context.AfterFunc(ctx, stop)()
		file, err := "", error(nil)
		l, err := a.DBX.Databases(jctx, s.Engine)
		if err == nil {
			i := slices.IndexFunc(l, func(d dbx.Database) bool { return d.Name == s.DB })
			if i < 0 {
				err = errors.New("базы больше нет")
			} else if err = a.DB.Room(s.Engine, s.DB, l[i].Size); err == nil {
				file, err = a.DB.Backup(jctx, j, s.Engine, s.DB)
			}
		}
		if err != nil {
			err = errors.New(dbx.ErrText(err))
		}
		var drop []string
		_ = a.Store.Update(func(d *store.Data) error {
			for i := range d.DB.Schedule {
				x := &d.DB.Schedule[i]
				if x.Engine != s.Engine || x.DB != s.DB {
					continue
				}
				x.Last, x.Error = time.Now(), ""
				if err != nil {
					x.Error = err.Error()
					return nil
				}
				x.Files = append(slices.Clone(x.Files), file)
				if n := len(x.Files) - x.Keep; n > 0 {
					drop = slices.Clone(x.Files[:n])
					x.Files = slices.Clone(x.Files[n:])
				}
			}
			return nil
		})
		for _, f := range drop {
			if e := a.DB.DeleteBackup(f); e == nil {
				fmt.Fprintln(j, "Удалена старая копия:", f)
			}
		}
		return err
	})
	_, _, cancel, done := j.Subscribe()
	defer cancel()
	<-done
	if v := j.View(); v.Status != "done" {
		log.Printf("копия %s/%s по расписанию: %s", s.Engine, s.DB, v.Error)
	}
}
