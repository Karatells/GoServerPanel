package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"goserverpanel/internal/jobs"
)

const reserve = 64 << 20 // столько места всегда остаётся свободным

// Op — операция над выбранными объектами.
type Op struct {
	Action    string            `json:"action"` // copy | move | delete | trash | perms | archive | extract
	Paths     []string          `json:"paths"`
	Dest      string            `json:"dest"`
	Decisions map[string]string `json:"decisions"` // путь → replace | skip | rename | merge | merge_skip
	FileMode  string            `json:"file_mode"`
	DirMode   string            `json:"dir_mode"`
	Owner     string            `json:"owner"`
	Recursive bool              `json:"recursive"`
	// архивы
	Name    string   `json:"name"`    // имя архива; при распаковке — новый каталог, пусто — прямо в Dest
	Format  string   `json:"format"`  // zip | tar | tar.gz | tar.bz2 | tar.xz | tar.zst | 7z
	Level   int      `json:"level"`   // 1–9
	Exclude []string `json:"exclude"` // маски имён, не попадающих в архив
	Items   []string `json:"items"`   // что распаковать, пусто — всё
	Base    string   `json:"base"`    // каталог внутри архива, от которого отсчитываются пути
	Exists  string   `json:"exists"`  // занятые имена при распаковке: rename | merge | merge_skip
	Trust   bool     `json:"trust"`   // не проверять степень сжатия

	User string `json:"-"` // кто удалил — для корзины
}

// Conflict — имя, занятое в каталоге назначения.
type Conflict struct {
	Path    string   `json:"path"`
	Name    string   `json:"name"`
	Src     Entry    `json:"src"`
	Dst     Entry    `json:"dst"`
	Options []string `json:"options"`
}

func options(srcDir, dstDir bool) []string {
	switch {
	case srcDir && dstDir:
		return []string{"merge", "merge_skip", "skip", "rename"}
	case srcDir || dstDir:
		return []string{"skip", "rename"}
	}
	return []string{"replace", "skip", "rename"}
}

func allowed(opts []string, d string) bool {
	for _, o := range opts {
		if o == d {
			return true
		}
	}
	return false
}

// run — состояние выполняемой операции.
type run struct {
	ctx     context.Context
	report  func(jobs.Progress)
	p       jobs.Progress
	last    time.Time
	errs    []string
	nerr    int
	skipped int
}

func (r *run) tick(bytes int64, files int, cur string) {
	r.p.Done += bytes
	r.p.Files += files
	if cur != "" {
		r.p.Current = cur
	}
	if r.report != nil && time.Since(r.last) > 200*time.Millisecond {
		r.last = time.Now()
		r.report(r.p)
	}
}

// fail запоминает ошибку объекта. Возвращает её, если продолжать бессмысленно.
func (r *run) fail(l loc, err error) error {
	if err == nil {
		return nil
	}
	if e := r.ctx.Err(); e != nil {
		return e
	}
	for _, stop := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS} {
		if errors.Is(err, stop) {
			return fmt.Errorf("%s: %w", l.abs(), stop)
		}
	}
	if r.nerr++; len(r.errs) < 50 {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		r.errs = append(r.errs, l.abs()+": "+err.Error())
	}
	return nil
}

func (r *run) finish(w io.Writer) error {
	if r.report != nil {
		r.report(r.p)
	}
	if r.skipped > 0 {
		fmt.Fprintf(w, "Пропущено: %d\n", r.skipped)
	}
	for _, e := range r.errs {
		fmt.Fprintln(w, e)
	}
	if r.nerr > len(r.errs) {
		fmt.Fprintf(w, "… и ещё %d\n", r.nerr-len(r.errs))
	}
	if r.nerr > 0 {
		return fmt.Errorf("не удалось обработать объектов: %d. %s", r.nerr, r.errs[0])
	}
	return nil
}

func (m *Manager) dest(p string) (loc, error) {
	d, err := m.at(p)
	if err != nil {
		return d, err
	}
	if st, err := d.lstat(); err != nil || !st.IsDir() {
		d.Close()
		return d, errors.New("каталог назначения не найден")
	}
	return d, nil
}

// Check проверяет операцию до запуска и возвращает совпадения имён, по которым ещё нет решения.
func (m *Manager) Check(op *Op) ([]Conflict, error) {
	if len(op.Paths) == 0 {
		return nil, errors.New("ничего не выбрано")
	}
	if len(op.Paths) > MaxList {
		return nil, errors.New("выбрано слишком много объектов")
	}
	switch op.Action {
	case "copy", "move":
	case "archive":
		return m.checkArchive(op)
	case "extract":
		return nil, m.checkExtract(op)
	case "delete", "trash", "perms":
		if op.Action == "perms" {
			if _, err := parsePerms(op); err != nil {
				return nil, err
			}
		}
		for _, p := range op.Paths {
			l, err := m.entry(p)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			l.Close()
		}
		return nil, nil
	default:
		return nil, errors.New("неизвестная операция")
	}
	d, err := m.dest(op.Dest)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var out []Conflict
	seen := map[string]bool{}
	for _, p := range op.Paths {
		c, err := m.check(op, p, d)
		if err != nil {
			return nil, err
		}
		name := filepath.Base(filepath.Clean(p))
		if seen[name] {
			return nil, errors.New("выбраны два объекта с именем " + name)
		}
		seen[name] = true
		if c != nil {
			out = append(out, *c)
		}
	}
	return out, nil
}

func (m *Manager) check(op *Op, p string, d loc) (*Conflict, error) {
	s, err := m.entry(p)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	defer s.Close()
	st, err := s.lstat()
	if err != nil {
		return nil, errors.New(p + ": не найден")
	}
	if st.IsDir() && s.contains(d) {
		return nil, errors.New("нельзя поместить каталог " + s.base() + " в него самого")
	}
	t := d.join(s.base())
	if t.same(s) {
		if op.Action == "move" {
			return nil, errors.New(s.base() + " уже находится в этом каталоге")
		}
		return nil, nil // копия рядом с оригиналом получит новое имя
	}
	ts, err := t.lstat()
	if err != nil {
		return nil, nil
	}
	opts := options(st.IsDir(), ts.IsDir())
	if allowed(opts, op.Decisions[p]) {
		return nil, nil
	}
	return &Conflict{Path: p, Name: s.base(), Src: m.describe(s, st), Dst: m.describe(t, ts), Options: opts}, nil
}

// Exec выполняет операцию. Одновременно идут не больше двух, остальные ждут.
func (m *Manager) Exec(ctx context.Context, op Op, report func(jobs.Progress), w io.Writer) error {
	report(jobs.Progress{Current: "в очереди"})
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	lowPriority()
	r := &run{ctx: ctx, report: report}
	var err error
	switch op.Action {
	case "copy", "move":
		err = m.transferAll(r, op)
	case "archive":
		err = m.archive(r, op)
	case "extract":
		err = m.extract(r, op)
	case "delete":
		err = m.each(r, op.Paths, func(l loc) error { return r.remove(l) })
	case "trash":
		err = m.each(r, op.Paths, func(l loc) error { return m.toTrash(r, l, op.User) })
	case "perms":
		p, perr := parsePerms(&op)
		if perr != nil {
			return perr
		}
		err = m.each(r, op.Paths, func(l loc) error { return r.perms(l, p, op.Recursive) })
	default:
		err = errors.New("неизвестная операция")
	}
	if ferr := r.finish(w); err == nil {
		err = ferr
	}
	return err
}

// lowPriority снижает приоритет диска для потока задачи, чтобы копирование не мешало сайтам.
// Поток не освобождается и завершится вместе с горутиной.
func lowPriority() {
	runtime.LockOSThread()
	const whoProcess, bestEffortLowest = 1, 2<<13 | 7
	_, _, _ = syscall.Syscall(syscall.SYS_IOPRIO_SET, whoProcess, 0, bestEffortLowest)
}

// each считает объём и вызывает fn для каждого выбранного объекта.
func (m *Manager) each(r *run, paths []string, fn func(loc) error) error {
	c := counter{}
	for _, p := range paths {
		if l, err := m.entry(p); err == nil {
			if st, err := l.lstat(); err == nil {
				if err := c.walk(r.ctx, l, st); err != nil {
					l.Close()
					return err
				}
			}
			l.Close()
		}
	}
	r.p.TotalFiles = c.files + c.dirs
	for _, p := range paths {
		l, err := m.entry(p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		err = fn(l)
		l.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func device(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Dev)
	}
	return 0
}

func (m *Manager) transferAll(r *run, op Op) error {
	d, err := m.dest(op.Dest)
	if err != nil {
		return err
	}
	defer d.Close()
	dst, err := d.lstat()
	if err != nil {
		return err
	}
	// Объём нужен для прогресса и проверки места; перенос внутри файловой системы мгновенный.
	c := counter{}
	moved := 0
	for _, p := range op.Paths {
		s, err := m.entry(p)
		if err != nil {
			return err
		}
		st, err := s.lstat()
		if err == nil && op.Action == "move" && device(st) == device(dst) {
			moved++
		} else if err == nil {
			err = c.walk(r.ctx, s, st)
		}
		s.Close()
		if err != nil {
			return err
		}
	}
	r.p.Total, r.p.TotalFiles = c.bytes, c.files+c.dirs+moved
	if free, err := d.free(); err == nil && c.bytes > 0 && c.bytes+reserve > free {
		return fmt.Errorf("не хватает места: нужно %d МБ, свободно %d МБ", c.bytes>>20, free>>20)
	}
	for _, p := range op.Paths {
		if err := m.transferOne(r, op, p, d); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) transferOne(r *run, op Op, p string, d loc) error {
	// совпадение могло появиться уже после проверки
	if c, err := m.check(&op, p, d); err != nil {
		return err
	} else if c != nil {
		return fmt.Errorf("%s: %w", c.Name, ErrExists)
	}
	s, err := m.entry(p)
	if err != nil {
		return err
	}
	defer s.Close()
	st, err := s.lstat()
	if err != nil {
		return err
	}
	t := d.join(s.base())
	if t.exists() {
		dec := op.Decisions[p]
		switch {
		case t.same(s) || dec == "rename":
			t = freeName(t, st.IsDir())
		case dec == "skip":
			r.skipped++
			return nil
		}
	}
	return r.transfer(s, t, op.Action == "move", op.Decisions[p] == "merge_skip")
}

// freeName подбирает свободное имя: «файл (копия).txt», «файл (копия 2).txt».
func freeName(l loc, dir bool) loc {
	name := l.base()
	ext := ""
	if !dir {
		ext = filepath.Ext(name)
		if strings.HasSuffix(strings.TrimSuffix(name, ext), ".tar") {
			ext = ".tar" + ext
		}
		if ext == name {
			ext = ""
		}
	}
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		suffix := " (копия)"
		if i > 1 {
			suffix = " (копия " + strconv.Itoa(i) + ")"
		}
		s := stem
		for len(s)+len(suffix)+len(ext) > 255 {
			r := []rune(s)
			s = string(r[:len(r)-1])
		}
		if c := l.with(s + suffix + ext); !c.exists() {
			return c
		}
	}
}

// transfer копирует или переносит объект. Каталоги объединяются; skip — не заменять файлы внутри них.
// По ссылкам не ходит: ссылка копируется как ссылка.
func (r *run) transfer(s, t loc, move, skip bool) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	st, err := s.lstat()
	if err != nil {
		return r.fail(s, err)
	}
	r.tick(0, 0, s.abs())
	old, oerr := t.lstat()
	exists := oerr == nil
	if exists {
		if st.IsDir() && old.IsDir() {
			return r.children(s, t, move, skip)
		}
		if st.IsDir() || old.IsDir() {
			return r.fail(s, errors.New("на месте файла каталог или наоборот"))
		}
		if skip {
			r.skipped++
			return nil
		}
	}
	if move {
		err := rename(s, t)
		if err == nil {
			r.tick(0, 1, "")
			return nil
		}
		if !errors.Is(err, syscall.EXDEV) {
			return r.fail(s, err)
		}
	}
	switch {
	case st.IsDir():
		if err := t.mkdir(0o700); err != nil {
			return r.fail(t, err)
		}
		if err := r.children(s, t, move, skip); err != nil {
			return err
		}
		return r.fail(t, r.setMeta(t, st, move))
	case st.Mode()&os.ModeSymlink != 0:
		target, err := s.root.Readlink(s.rel)
		if err == nil && exists {
			err = t.root.Remove(t.rel)
		}
		if err == nil {
			err = t.root.Symlink(target, t.rel)
		}
		if err != nil {
			return r.fail(s, err)
		}
	case st.Mode().IsRegular():
		f, fst, err := s.open(os.O_RDONLY)
		if err != nil {
			return r.fail(s, err)
		}
		err = put(t, &progReader{r: r, f: f}, fst.Mode(), func(out *os.File) error {
			if n, err := out.Stat(); err != nil || n.Size() != r.lastSize(f, fst) {
				return errors.New("файл изменился во время копирования")
			}
			if move && !exists {
				uid, gid := owner(fst)
				if err := chown(out, uid, gid); err != nil {
					return err
				}
				if err := out.Chmod(fst.Mode().Perm()); err != nil {
					return err
				}
			}
			tv := syscall.NsecToTimeval(fst.ModTime().UnixNano())
			return syscall.Futimes(int(out.Fd()), []syscall.Timeval{tv, tv})
		})
		f.Close()
		if err != nil {
			return r.fail(s, err)
		}
	default:
		return r.fail(s, errors.New("сокеты, каналы и устройства не копируются"))
	}
	r.tick(0, 1, "")
	if move {
		return r.fail(s, s.root.Remove(s.rel))
	}
	return nil
}

func (r *run) lastSize(f *os.File, st os.FileInfo) int64 {
	if now, err := f.Stat(); err == nil {
		return now.Size()
	}
	return st.Size()
}

func (r *run) children(s, t loc, move, skip bool) error {
	ns, err := s.names()
	if err != nil {
		return r.fail(s, err)
	}
	sort.Strings(ns)
	for _, n := range ns {
		if err := r.transfer(s.join(n), t.join(n), move, skip); err != nil {
			return err
		}
	}
	r.tick(0, 1, "")
	if move {
		_ = s.root.Remove(s.rel) // непустой останется: в нём пропущенные файлы
	}
	return nil
}

// setMeta переносит права каталога, а при переносе между дисками и владельца.
func (r *run) setMeta(t loc, st os.FileInfo, move bool) error {
	f, _, err := t.open(os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	if move {
		uid, gid := owner(st)
		if err := chown(f, uid, gid); err != nil {
			return err
		}
	}
	return f.Chmod(st.Mode().Perm())
}

type progReader struct {
	r *run
	f *os.File
}

func (p *progReader) Read(b []byte) (int, error) {
	if err := p.r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.f.Read(b)
	p.r.tick(int64(n), 0, "")
	return n, err
}

// remove удаляет объект безвозвратно.
func (r *run) remove(l loc) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	st, err := l.lstat()
	if err != nil {
		return r.fail(l, err)
	}
	r.tick(0, 0, l.abs())
	if st.IsDir() {
		f, _, err := l.open(os.O_RDONLY)
		if err != nil {
			return r.fail(l, err)
		}
		ns, err := f.Readdirnames(-1) // вместе со служебными, иначе каталог не удалить
		f.Close()
		if err != nil {
			return r.fail(l, err)
		}
		for _, n := range ns {
			if err := r.remove(l.join(n)); err != nil {
				return err
			}
		}
	}
	if err := l.root.Remove(l.rel); err != nil {
		return r.fail(l, err)
	}
	r.tick(0, 1, "")
	return nil
}

type permSet struct {
	file, dir os.FileMode
	setFile   bool
	setDir    bool
	uid, gid  int
	setOwner  bool
}

func parsePerms(op *Op) (p permSet, err error) {
	mode := func(s string) (os.FileMode, bool, error) {
		if s == "" {
			return 0, false, nil
		}
		v, err := strconv.ParseUint(s, 8, 32)
		if err != nil || v > 0o777 {
			return 0, false, errors.New("права задаются тремя восьмеричными цифрами, например 644")
		}
		return os.FileMode(v), true, nil
	}
	if p.file, p.setFile, err = mode(op.FileMode); err != nil {
		return p, err
	}
	if p.dir, p.setDir, err = mode(op.DirMode); err != nil {
		return p, err
	}
	if op.Owner != "" {
		u, err := user.Lookup(op.Owner)
		if err != nil {
			return p, errors.New("пользователь " + op.Owner + " не найден")
		}
		p.uid, _ = strconv.Atoi(u.Uid)
		p.gid, _ = strconv.Atoi(u.Gid)
		p.setOwner = true
	}
	if !p.setFile && !p.setDir && !p.setOwner {
		return p, errors.New("не задано ни прав, ни владельца")
	}
	return p, nil
}

func (r *run) perms(l loc, p permSet, recursive bool) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	st, err := l.lstat()
	if err != nil {
		return r.fail(l, err)
	}
	r.tick(0, 1, l.abs())
	if !st.IsDir() && !st.Mode().IsRegular() {
		r.skipped++ // ссылки и сокеты не трогаем
		return nil
	}
	if st.IsDir() && recursive {
		ns, err := l.names()
		if err != nil {
			return r.fail(l, err)
		}
		for _, n := range ns {
			if err := r.perms(l.join(n), p, true); err != nil {
				return err
			}
		}
	}
	f, st, err := l.open(os.O_RDONLY)
	if err != nil {
		return r.fail(l, err)
	}
	defer f.Close()
	// Жёсткая ссылка может вести на чужой файл: сменив владельца здесь, мы отдали бы и его.
	if s, ok := st.Sys().(*syscall.Stat_t); ok && !st.IsDir() && s.Nlink > 1 {
		return r.fail(l, errors.New("у файла несколько жёстких ссылок, права не изменены"))
	}
	if p.setOwner {
		if err := f.Chown(p.uid, p.gid); err != nil {
			return r.fail(l, err)
		}
	}
	if st.IsDir() && p.setDir {
		return r.fail(l, f.Chmod(p.dir))
	}
	if !st.IsDir() && p.setFile {
		return r.fail(l, f.Chmod(p.file))
	}
	return nil
}
