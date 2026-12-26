package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"goserverpanel/internal/execx"
	"goserverpanel/internal/files"
	"goserverpanel/internal/jobs"
	"goserverpanel/internal/store"
)

const filesJob = "files"

// deleteConfirm — удаление навсегда большего числа объектов требует пароля.
const deleteConfirm = 1000

func (a *App) filesPrefs() (p store.FilesPrefs) {
	a.Store.View(func(d *store.Data) { p = d.Files })
	return p
}

// fileErr переводит системные ошибки: «statat a/b: no such file or directory» пользователю мало что говорит.
func fileErr(err error) string {
	var pe *fs.PathError
	where := ""
	if errors.As(err, &pe) && pe.Path != "" && pe.Path != "." {
		where = ": " + filepath.Base(pe.Path)
	}
	for _, k := range []struct {
		is   error
		text string
	}{
		{fs.ErrNotExist, "нет такого файла или каталога"},
		{fs.ErrPermission, "система не разрешает это действие"},
		{syscall.ENOSPC, "на диске не осталось места"},
		{syscall.EROFS, "диск доступен только для чтения"},
		{syscall.ENAMETOOLONG, "слишком длинное имя"},
		{syscall.ENOTDIR, "это не каталог"},
	} {
		if errors.Is(err, k.is) {
			return k.text + where
		}
	}
	return err.Error()
}

// filesFail различает ситуации, в которых интерфейс должен спросить пользователя.
func filesFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrChanged):
		writeJSON(w, 409, map[string]any{"error": err.Error(), "changed": true})
	case errors.Is(err, files.ErrExists):
		writeJSON(w, 409, map[string]any{"error": err.Error(), "exists": true})
	default:
		fail(w, 400, fileErr(err))
	}
}

func conflicts(w http.ResponseWriter, c ...files.Conflict) {
	writeJSON(w, 409, map[string]any{"error": "имя уже занято", "conflicts": c})
}

func (a *App) needElevate(w http.ResponseWriter, r *http.Request, msg string) bool {
	if a.elevated5(r) {
		return false
	}
	writeJSON(w, 403, map[string]any{"error": msg, "need_elevate": true, "need_totp": a.userFrom(r).TOTPEnabled})
	return true
}

// names — короткое описание выбранных объектов для журнала и названия задачи.
func names(paths []string) string {
	if len(paths) == 1 {
		return paths[0]
	}
	return fmt.Sprintf("%s и ещё %d", paths[0], len(paths)-1)
}

func (a *App) handleFilesList(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	prefs := a.filesPrefs()
	out := map[string]any{"path": "", "roots": a.Files.Roots(), "extra_roots": append([]string{}, prefs.Roots...), "favorites": append([]string{}, prefs.Favorites...), "entries": []files.Entry{}, "trash": !prefs.TrashOff, "trash_days": prefs.Days(), "web_user": a.Cfg.WebUser, "nginx_dir": a.Nginx.ConfDir()}
	if p != "" {
		ents, truncated, err := a.Files.List(p)
		if err != nil {
			fail(w, 400, fileErr(err))
			return
		}
		out["path"], out["entries"], out["truncated"] = filepath.Clean(p), ents, truncated
	}
	writeJSON(w, 200, out)
}

func (a *App) handleFilesStat(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("hash") == "1"
	limit := 5 * time.Second
	if hash {
		limit = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	in, err := a.Files.Stat(ctx, r.URL.Query().Get("path"), hash)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	writeJSON(w, 200, in)
}

func (a *App) handleFilesRead(w http.ResponseWriter, r *http.Request) {
	s, enc, tag, err := a.Files.Read(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	writeJSON(w, 200, map[string]any{"content": s, "encoding": enc, "etag": tag})
}

func (a *App) handleFilesWrite(w http.ResponseWriter, r *http.Request) {
	var in struct{ Path, Content, Encoding, Etag string }
	if !decodeMax(w, r, &in, 3*files.MaxEdit) { // в JSON текст длиннее исходного
		return
	}
	tag, err := a.Files.Write(in.Path, in.Content, in.Encoding, in.Etag)
	if err != nil {
		filesFail(w, err)
		return
	}
	a.audit(r, "file.write", in.Path)
	writeJSON(w, 200, map[string]any{"ok": true, "etag": tag})
}

func (a *App) handleFilesCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string
		Dir  bool
	}
	if !decode(w, r, &in) {
		return
	}
	do, action := a.Files.Create, "file.create"
	if in.Dir {
		do, action = a.Files.Mkdir, "file.mkdir"
	}
	if err := do(in.Path); err != nil {
		filesFail(w, err)
		return
	}
	a.audit(r, action, in.Path)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleFilesRename(w http.ResponseWriter, r *http.Request) {
	var in struct{ From, To string }
	if !decode(w, r, &in) {
		return
	}
	if err := a.Files.Rename(in.From, in.To); err != nil {
		filesFail(w, err)
		return
	}
	a.audit(r, "file.rename", in.From+" → "+in.To)
	writeJSON(w, 200, map[string]any{"ok": true})
}

var opTitle = map[string]string{"copy": "Копирование", "move": "Перенос", "delete": "Удаление", "trash": "Удаление в корзину", "perms": "Изменение прав", "archive": "Создание архива", "extract": "Распаковка"}

func (a *App) handleFilesOp(w http.ResponseWriter, r *http.Request) {
	var op files.Op
	if !decodeMax(w, r, &op, 8<<20) {
		return
	}
	op.User = a.userFrom(r).Username
	if op.Action == "trash" && a.filesPrefs().TrashOff {
		fail(w, 400, "корзина отключена")
		return
	}
	list, err := a.Files.Check(&op)
	if err != nil {
		filesFail(w, err)
		return
	}
	if len(list) > 0 {
		conflicts(w, list...)
		return
	}
	if op.Action == "perms" && op.Owner == "root" && a.needElevate(w, r, "передача файлов пользователю root требует подтверждения паролем") {
		return
	}
	if op.Action == "delete" && !a.elevated5(r) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		n := a.Files.CountUpTo(ctx, op.Paths, deleteConfirm+1)
		cancel()
		if (n > deleteConfirm || ctx.Err() == context.DeadlineExceeded) && a.needElevate(w, r, "удаление навсегда более "+strconv.Itoa(deleteConfirm)+" объектов требует подтверждения паролем") {
			return
		}
	}
	detail := names(op.Paths)
	if op.Dest != "" {
		detail += " → " + op.Dest
	}
	if op.Name != "" {
		detail += "/" + op.Name
	}
	if op.Action == "perms" {
		detail += " " + strings.Join(strings.Fields(op.FileMode+" "+op.DirMode+" "+op.Owner), " ")
	}
	j := a.Jobs.StartKind(filesJob, opTitle[op.Action]+": "+filepath.Base(names(op.Paths)), func(ctx context.Context, j *jobs.Job) error {
		err := a.Files.Exec(ctx, op, j.SetProgress, j)
		result := "готово"
		if err != nil {
			result = fileErr(err)
		}
		a.audit(r, "file."+op.Action, detail+": "+result)
		return err
	})
	writeJSON(w, 200, map[string]any{"job": j.ID})
}

// ---------- просмотр ----------

func (a *App) handleFilesTail(w http.ResponseWriter, r *http.Request) {
	from, err := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	if err != nil {
		from = -1
	}
	t, err := a.Files.Tail(r.URL.Query().Get("path"), from, 1000)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	writeJSON(w, 200, t)
}

func (a *App) handleFilesCheck(w http.ResponseWriter, r *http.Request) {
	var in struct{ Content string }
	if !decodeMax(w, r, &in, 3*files.MaxEdit) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p, err := files.CheckPHP(ctx, in.Content)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"problem": p})
}

// handleFilesView показывает картинки, звук, видео и PDF. Тип берётся из списка, а не из содержимого,
// и страница изолируется: даже SVG со скриптом не получит доступа к панели.
func (a *App) handleFilesView(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	ctype := files.ViewTypes[strings.ToLower(filepath.Ext(p))]
	if ctype == "" {
		fail(w, 400, "этот тип файлов в панели не показывается — скачайте его")
		return
	}
	f, st, err := a.Files.Open(p)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	if ctype == "application/pdf" {
		h.Del("Content-Security-Policy") // встроенный просмотрщик PDF с ограничениями не запускается; скриптов страницы в PDF нет
	} else {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// ---------- архивы ----------

func (a *App) handleArchiveList(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	list, partial, err := a.Files.ListArchive(ctx, r.URL.Query().Get("path"))
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	writeJSON(w, 200, map[string]any{"entries": list, "partial": partial})
}

func (a *App) handleArchiveTools(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"missing": files.MissingTools(), "packages": files.ArchiveTools})
}

func (a *App) handleArchiveInstall(w http.ResponseWriter, r *http.Request) {
	var in struct{ Tool string }
	if !decode(w, r, &in) {
		return
	}
	pkg, ok := files.ArchiveTools[in.Tool]
	if !ok {
		fail(w, 400, "неизвестная программа")
		return
	}
	a.audit(r, "package.install", pkg)
	j := a.Jobs.StartKind(filesJob, "Установка пакета "+pkg, func(ctx context.Context, j *jobs.Job) error {
		ctx = context.WithoutCancel(ctx) // оборванный dpkg оставил бы пакеты полуустановленными
		j.SetProgress(jobs.Progress{Current: "apt-get install " + pkg})
		o := execx.Opts{Stdout: j, Env: []string{"DEBIAN_FRONTEND=noninteractive"}}
		if _, err := a.Run.Do(ctx, o, "apt-get", "install", "-y", "--no-install-recommends", pkg); err == nil {
			return nil
		}
		if _, err := a.Run.Do(ctx, o, "apt-get", "update"); err != nil {
			return err
		}
		_, err := a.Run.Do(ctx, o, "apt-get", "install", "-y", "--no-install-recommends", pkg)
		return err
	})
	writeJSON(w, 200, map[string]any{"job": j.ID})
}

func (a *App) handleFilesJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.Jobs.List(filesJob, time.Now().Add(-time.Minute)))
}

func (a *App) handleFilesJobCancel(w http.ResponseWriter, r *http.Request) {
	j := a.Jobs.Get(r.PathValue("id"))
	if j == nil || !j.Cancel() {
		fail(w, 404, "задача не найдена или её нельзя отменить")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- загрузка ----------

// uploads — куда идёт загрузка: в каталоги сайтов или во временный каталог импорта баз.
func (a *App) uploads(r *http.Request) *files.Manager {
	if strings.HasPrefix(r.URL.Path, "/api/dbupload") {
		return a.Imports
	}
	return a.Files
}

func (a *App) handleUploadStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir, Name, Decision string
		Size                int64
	}
	if !decode(w, r, &in) {
		return
	}
	if m := a.uploads(r); m == a.Imports { // имя выбирает браузер, каталог — панель
		in.Dir, in.Name, in.Decision = m.Roots()[0], filepath.Base(in.Name), "rename"
	}
	u, c, err := a.uploads(r).StartUpload(in.Dir, in.Name, in.Size, in.Decision)
	switch {
	case err != nil:
		filesFail(w, err)
	case c != nil:
		conflicts(w, *c)
	default:
		writeJSON(w, 200, u)
	}
}

func (a *App) handleUploadState(w http.ResponseWriter, r *http.Request) {
	u, err := a.uploads(r).UploadState(r.PathValue("id"))
	if err != nil {
		fail(w, 404, fileErr(err))
		return
	}
	writeJSON(w, 200, u)
}

func (a *App) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	off, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil {
		fail(w, 400, "некорректная позиция")
		return
	}
	n, err := a.uploads(r).UploadChunk(r.PathValue("id"), off, http.MaxBytesReader(w, r.Body, files.MaxChunk))
	if err != nil {
		writeJSON(w, 409, map[string]any{"error": fileErr(err), "received": n})
		return
	}
	writeJSON(w, 200, map[string]any{"received": n})
}

func (a *App) handleUploadFinish(w http.ResponseWriter, r *http.Request) {
	var in struct{ Decision string }
	if !decode(w, r, &in) {
		return
	}
	p, c, err := a.uploads(r).FinishUpload(r.PathValue("id"), in.Decision)
	switch {
	case err != nil:
		filesFail(w, err)
	case c != nil:
		conflicts(w, *c)
	default:
		if a.uploads(r) == a.Imports {
			p = filepath.Base(p)
		} else if p != "" {
			a.audit(r, "file.upload", p)
		}
		writeJSON(w, 200, map[string]any{"path": p})
	}
}

func (a *App) handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	if err := a.uploads(r).CancelUpload(r.PathValue("id")); err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- скачивание ----------

func attachment(w http.ResponseWriter, ctype, name string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
}

func (a *App) handleFilesDownload(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	f, st, err := a.Files.Open(p)
	if err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	defer f.Close()
	name := filepath.Base(p)
	attachment(w, "application/octet-stream", name)
	if r.Header.Get("Range") == "" {
		a.audit(r, "file.download", p)
	}
	http.ServeContent(w, r, name, st.ModTime(), f)
}

type bundle struct {
	paths []string
	user  string
	exp   time.Time
}

// handleBundleCreate выдаёт одноразовую ссылку: список путей может не поместиться в адрес.
func (a *App) handleBundleCreate(w http.ResponseWriter, r *http.Request) {
	var in struct{ Paths []string }
	if !decodeMax(w, r, &in, 8<<20) {
		return
	}
	if err := a.Files.CheckPaths(in.Paths); err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	tok := store.NewID() + store.NewID()
	a.mu.Lock()
	if a.bundles == nil {
		a.bundles = map[string]bundle{}
	}
	for k, b := range a.bundles {
		if time.Now().After(b.exp) {
			delete(a.bundles, k)
		}
	}
	a.bundles[tok] = bundle{in.Paths, a.userFrom(r).ID, time.Now().Add(2 * time.Minute)}
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"token": tok})
}

func (a *App) handleBundleGet(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	a.mu.Lock()
	b, ok := a.bundles[tok]
	delete(a.bundles, tok)
	a.mu.Unlock()
	if !ok || time.Now().After(b.exp) || b.user != a.userFrom(r).ID {
		fail(w, 404, "ссылка устарела: нажмите «Скачать» ещё раз")
		return
	}
	name := filepath.Base(b.paths[0])
	if len(b.paths) > 1 {
		name = filepath.Base(filepath.Dir(b.paths[0]))
	}
	attachment(w, "application/zip", name+".zip")
	a.audit(r, "file.download", names(b.paths))
	if err := a.Files.WriteZip(r.Context(), w, b.paths); err != nil {
		if r.Context().Err() == nil {
			log.Printf("архив для скачивания: %v", err)
		}
		panic(http.ErrAbortHandler)
	}
}

// ---------- корзина и настройки ----------

func (a *App) handleTrashList(w http.ResponseWriter, r *http.Request) {
	list, err := a.Files.Trash()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	prefs := a.filesPrefs()
	writeJSON(w, 200, map[string]any{"items": list, "trash": !prefs.TrashOff, "trash_days": prefs.Days()})
}

func (a *App) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	var in struct{ Decision string }
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	// возврат между дисками может быть долгим и не должен обрываться вместе с запросом
	c, err := a.Files.Restore(context.WithoutCancel(r.Context()), id, in.Decision)
	switch {
	case err != nil:
		filesFail(w, err)
	case c != nil:
		conflicts(w, *c)
	default:
		a.audit(r, "file.restore", id)
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}

func (a *App) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.Files.Purge(id); err != nil {
		fail(w, 400, fileErr(err))
		return
	}
	a.audit(r, "file.purge", id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleTrashEmpty(w http.ResponseWriter, r *http.Request) {
	n, err := a.Files.PurgeOlder(0)
	a.audit(r, "file.purge", fmt.Sprintf("вся корзина, объектов: %d", n))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "removed": n})
}

func (a *App) handleFilesSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Trash bool `json:"trash"`
		Days  int  `json:"trash_days"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Days < 1 || in.Days > 365 {
		fail(w, 400, "срок хранения — от 1 до 365 дней")
		return
	}
	if err := a.Store.Update(func(d *store.Data) error {
		d.Files.TrashOff, d.Files.TrashDays = !in.Trash, in.Days
		return nil
	}); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.audit(r, "file.settings", fmt.Sprintf("корзина: %v, дней: %d", in.Trash, in.Days))
	writeJSON(w, 200, map[string]any{"ok": true})
}

// loadRoots применяет каталоги, добавленные в панели. Пропавшие с диска остаются в списке, но недоступны.
func (a *App) loadRoots() {
	a.Files.SetRoots(append(append([]string{}, a.Cfg.FilesRoots...), a.filesPrefs().Roots...))
}

func (a *App) handleFilesRoots(w http.ResponseWriter, r *http.Request) {
	var in struct{ Roots []string }
	if !decode(w, r, &in) {
		return
	}
	if len(in.Roots) > 50 {
		fail(w, 400, "слишком много каталогов")
		return
	}
	old := a.filesPrefs().Roots
	forbidden := []string{a.Cfg.DataDir, a.Cfg.Dir}
	out := []string{}
	for _, p := range in.Roots {
		if !slices.Contains(old, p) { // прежние не проверяются: каталог мог временно пропасть
			real, err := files.CheckRoot(p, forbidden)
			if err != nil {
				fail(w, 400, p+": "+err.Error())
				return
			}
			p = real
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if a.needElevate(w, r, "изменение списка разрешённых каталогов требует подтверждения паролем") {
		return
	}
	if err := a.Store.Update(func(d *store.Data) error { d.Files.Roots = out; return nil }); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.loadRoots()
	a.audit(r, "file.roots", strings.Join(out, ", "))
	writeJSON(w, 200, map[string]any{"roots": a.Files.Roots()})
}

func (a *App) handleFilesFavorites(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string
		On   bool
	}
	if !decode(w, r, &in) {
		return
	}
	if in.On {
		if err := a.Files.CheckPaths([]string{in.Path}); err != nil && !slices.Contains(a.Files.Roots(), in.Path) {
			fail(w, 400, fileErr(err))
			return
		}
	}
	var list []string
	err := a.Store.Update(func(d *store.Data) error {
		list = slices.DeleteFunc(slices.Clone(d.Files.Favorites), func(x string) bool { return x == in.Path })
		if in.On {
			if len(list) >= 50 {
				return errors.New("в избранном уже 50 каталогов")
			}
			list = append(list, in.Path)
		}
		d.Files.Favorites = list
		return nil
	})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"favorites": append([]string{}, list...)})
}

// handleFilesSearch отдаёт находки построчно (NDJSON) по мере появления, последней строкой — итог.
func (a *App) handleFilesSearch(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	enc := json.NewEncoder(w)
	fl := http.NewResponseController(w)
	started := false
	last := time.Now()
	start := func() {
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-Accel-Buffering", "no")
		}
	}
	partial, err := a.Files.Search(ctx, v.Get("path"), files.Query{Name: v.Get("name"), Text: v.Get("text"), Regexp: v.Get("regexp") == "1", Case: v.Get("case") == "1"}, func(f files.Found) error {
		start()
		if err := enc.Encode(f); err != nil {
			return err
		}
		if time.Since(last) > 100*time.Millisecond {
			last = time.Now()
			_ = fl.Flush()
		}
		return nil
	})
	late := errors.Is(err, context.DeadlineExceeded)
	if err != nil && !late && !started {
		fail(w, 400, fileErr(err))
		return
	}
	start()
	end := map[string]any{"end": true, "partial": partial, "timeout": late}
	if err != nil && !late {
		end["error"] = fileErr(err)
	}
	_ = enc.Encode(end)
}

func (a *App) handleFilesThumb(w http.ResponseWriter, r *http.Request) {
	b, ctype, err := a.Files.Thumb(r.Context(), r.URL.Query().Get("path"))
	if err != nil {
		fail(w, 404, fileErr(err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=604800") // в адресе есть время изменения файла
	_, _ = w.Write(b)
}

// MaintainFiles раз в час убирает просроченное из корзины и брошенные загрузки.
func (a *App) MaintainFiles(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		a.Files.CleanUploads()
		if n, err := a.Files.PurgeOlder(time.Duration(a.filesPrefs().Days()) * 24 * time.Hour); err != nil {
			log.Printf("корзина: %v", err)
		} else if n > 0 {
			log.Printf("корзина: удалено просроченных объектов: %d", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func decodeMax(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	return decodeBody(w, http.MaxBytesReader(w, r.Body, max), v)
}
