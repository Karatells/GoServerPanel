package nginx

// Все изменения файлов nginx проходят через одну очередь: сначала кандидат
// проверяется nginx -t в копии конфигурации (боевые файлы не трогаются), затем
// записывается, и после reload проверяется, что nginx действительно принял его.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// change — новое состояние одного пути.
type change struct {
	path   string
	data   []byte
	mode   os.FileMode
	link   string // если не пусто — символическая ссылка
	delete bool
}

type saved struct {
	path   string
	data   []byte
	mode   os.FileMode
	link   string
	absent bool
}

func snapshot(path string) (saved, error) {
	s := saved{path: path}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		s.absent = true
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.mode = st.Mode().Perm()
	if st.Mode()&fs.ModeSymlink != 0 {
		s.link, err = os.Readlink(path)
		return s, err
	}
	s.data, err = os.ReadFile(path)
	return s, err
}

func (s saved) change() change {
	return change{path: s.path, data: s.data, mode: s.mode, link: s.link, delete: s.absent}
}

func write(c change) error {
	if c.delete {
		if err := os.Remove(c.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	if c.link != "" {
		_ = os.Remove(c.path)
		return os.Symlink(c.link, c.path)
	}
	mode := c.mode
	if mode == 0 {
		mode = 0o644
	}
	return atomicWrite(c.path, c.data, mode)
}

// ---------- проверка в копии ----------

type staging struct {
	dir   string
	roots []string // боевые каталоги, длинные первыми
	copy  map[string]string
}

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

func (st *staging) mapped(path string) (string, bool) {
	for _, r := range st.roots {
		if within(path, r) {
			return st.copy[r] + path[len(r):], true
		}
	}
	return path, false
}

func (st *staging) rewrite(b []byte) []byte {
	for _, r := range st.roots {
		b = bytes.ReplaceAll(b, []byte(r+"/"), []byte(st.copy[r]+"/"))
	}
	return b
}

func (st *staging) restore(msg string) string {
	for _, r := range st.roots {
		msg = strings.ReplaceAll(msg, st.copy[r], r)
	}
	return msg
}

func (st *staging) put(c change) error {
	p, ok := st.mapped(c.path)
	if !ok {
		return nil
	}
	c.path = p
	if c.link != "" {
		c.link, _ = st.mapped(c.link)
	} else {
		c.data = st.rewrite(c.data)
	}
	return write(c)
}

func (m *Manager) newStaging() (*staging, error) {
	dir, err := os.MkdirTemp("", "gsp-nginx-")
	if err != nil {
		return nil, err
	}
	st := &staging{dir: dir, copy: map[string]string{}}
	conf := filepath.Clean(m.confDir())
	st.roots = []string{conf}
	for _, d := range []string{m.Cfg.NginxAvailable, m.Cfg.NginxEnabled} {
		if d != "" && !within(filepath.Clean(d), conf) {
			st.roots = append(st.roots, filepath.Clean(d))
		}
	}
	for i, r := range st.roots {
		st.copy[r] = filepath.Join(dir, "r"+strconv.Itoa(i))
	}
	sort.Slice(st.roots, func(i, j int) bool { return len(st.roots[i]) > len(st.roots[j]) })
	for _, root := range st.roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				if os.IsNotExist(werr) {
					return nil
				}
				return werr
			}
			dst, _ := st.mapped(path)
			switch {
			case d.IsDir():
				return os.MkdirAll(dst, 0o700)
			case d.Type()&fs.ModeSymlink != 0:
				target, err := os.Readlink(path)
				if err != nil {
					return err
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(path), target)
				}
				target, _ = st.mapped(target)
				return os.Symlink(target, dst)
			case d.Type().IsRegular():
				b, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				return os.WriteFile(dst, st.rewrite(b), 0o600)
			}
			return nil
		})
		if err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
	}
	return st, nil
}

// testCandidate проверяет изменения в копии. Без dry-run и при наличии nginx.conf;
// иначе проверка произойдёт на боевых файлах в commit.
func (m *Manager) testCandidate(ctx context.Context, changes []change) (out string, staged bool, err error) {
	if m.Run.DryRun {
		return "", false, nil
	}
	if _, serr := os.Stat(filepath.Join(m.confDir(), "nginx.conf")); serr != nil {
		return "", false, nil
	}
	st, err := m.newStaging()
	if err != nil {
		return "", false, fmt.Errorf("копия конфигурации для проверки: %w", err)
	}
	defer os.RemoveAll(st.dir)
	for _, c := range changes {
		if err := st.put(c); err != nil {
			return "", false, err
		}
	}
	main, _ := st.mapped(filepath.Join(filepath.Clean(m.confDir()), "nginx.conf"))
	out, terr := m.Run.Do(ctx, optsNone, m.Cfg.NginxBin, "-t", "-c", main)
	out = st.restore(out)
	if terr != nil {
		return out, true, fmt.Errorf("nginx -t: %s", out)
	}
	return out, true, nil
}

// commit применяет изменения. Вызывающий держит m.mu.
func (m *Manager) commit(ctx context.Context, changes []change, checkOnly bool) (string, error) {
	nt := noteFrom(ctx)
	previous := 0
	if !checkOnly {
		if p := m.PendingChange(); p != nil {
			return "", fmt.Errorf("сначала подтвердите или отмените предыдущее изменение («%s»)", p.What)
		}
		var err error
		if previous, err = m.record("—", "изменения в обход панели"); err != nil {
			return "", fmt.Errorf("история конфигурации: %w", err)
		}
	}
	out, staged, err := m.testCandidate(ctx, changes)
	if err != nil {
		return out, err
	}
	if checkOnly && staged {
		return out, nil
	}
	var before []saved
	rollback := func() {
		for i := len(before) - 1; i >= 0; i-- {
			_ = write(before[i].change())
		}
	}
	for _, c := range changes {
		s, err := snapshot(c.path)
		if err != nil {
			rollback()
			return out, err
		}
		if err := write(c); err != nil {
			rollback()
			return out, err
		}
		before = append(before, s)
	}
	if !m.Run.DryRun && !m.Installed() {
		if checkOnly {
			rollback()
		}
		if !checkOnly {
			_, _ = m.record(nt.who, nt.what)
		}
		return out, nil // проверять и перезагружать нечего
	}
	live, terr := m.Test(ctx)
	if terr != nil {
		rollback()
		return live, fmt.Errorf("nginx -t: %s", live)
	}
	if checkOnly {
		rollback()
		return live, nil
	}
	if err := m.reloadVerified(ctx); err != nil {
		rollback()
		if rerr := m.reloadVerified(ctx); rerr != nil {
			return live, fmt.Errorf("%w; откат файлов выполнен, но перезагрузить nginx не удалось: %v", err, rerr)
		}
		return live, fmt.Errorf("%w — изменения отменены", err)
	}
	current, err := m.record(nt.who, nt.what)
	if err != nil {
		return live, fmt.Errorf("изменения применены, но не записаны в историю: %w", err)
	}
	if nt.confirm && previous > 0 && current != previous && risky(before, changes) {
		if err := m.startPending(Pending{Previous: previous, Current: current, Deadline: time.Now().Add(ConfirmFor), What: nt.what, Undo: nt.undo}); err != nil {
			return live, err
		}
	}
	return live, nil
}

// ---------- проверка после reload ----------

// workers возвращает PID главного процесса nginx и его рабочих.
func (m *Manager) workers() (master int, kids map[int]bool) {
	pidFile := m.PidFile
	if pidFile == "" {
		pidFile = "/run/nginx.pid"
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, nil
	}
	master, err = strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || master <= 1 {
		return 0, nil
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(master)); err != nil {
		return 0, nil
	}
	kids = map[int]bool{}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(st)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(f) > 1 && f[1] == strconv.Itoa(master) {
			kids[pid] = true
		}
	}
	return master, kids
}

// emergSince возвращает первую строку [emerg], появившуюся в журнале после offset.
func emergSince(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() < offset {
		offset = 0 // журнал ротировали
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "[emerg]") {
			return l
		}
	}
	return ""
}

func (m *Manager) quiet() time.Duration {
	if m.ReloadWait != 0 && m.ReloadWait < time.Second {
		return m.ReloadWait / 4
	}
	return 900 * time.Millisecond // повторы bind идут каждые 500 мс
}

// waitQuiet ждёт, пока файл не перестанет расти (не дольше 6 секунд).
func waitQuiet(ctx context.Context, path string, quiet time.Duration) {
	var size int64 = -1
	last, deadline := time.Now(), time.Now().Add(6*time.Second)
	for time.Now().Before(deadline) {
		var now int64
		if st, err := os.Stat(path); err == nil {
			now = st.Size()
		}
		if now != size {
			size, last = now, time.Now()
		} else if time.Since(last) >= quiet {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// reloadVerified перезагружает nginx и ждёт новых рабочих процессов: команда reload
// завершается успешно и тогда, когда nginx отверг конфиг (например, порт занят).
func (m *Manager) reloadVerified(ctx context.Context) error {
	if m.Run.DryRun {
		return m.Reload(ctx)
	}
	master, old := m.workers()
	errLog := filepath.Join(m.Cfg.NginxLogDir, "error.log")
	var offset int64
	if st, err := os.Stat(errLog); err == nil {
		offset = st.Size()
	}
	if err := m.Reload(ctx); err != nil {
		return fmt.Errorf("перезагрузка nginx не удалась: %w", err)
	}
	if master == 0 {
		return nil // nginx не запущен — проверять нечего
	}
	wait := m.ReloadWait
	if wait == 0 {
		wait = 8 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		if l := emergSince(errLog, offset); l != "" {
			// при ошибке bind nginx повторяет попытки ещё несколько секунд и всё это время
			// пишет [emerg]; ждём, пока он закончит, иначе эти строки спутаются с откатом
			waitQuiet(ctx, errLog, m.quiet())
			return fmt.Errorf("nginx не принял конфигурацию: %s", l)
		}
		_, now := m.workers()
		for pid := range now {
			if !old[pid] {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("nginx не принял конфигурацию: новые рабочие процессы не появились (см. %s)", errLog)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ReloadChecked — кнопка «Перезагрузить»: проверка и reload в общей очереди.
func (m *Manager) ReloadChecked(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if out, err := m.Test(ctx); err != nil {
		return fmt.Errorf("nginx -t: %s", out)
	}
	return m.reloadVerified(ctx)
}
