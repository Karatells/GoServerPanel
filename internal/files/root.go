// Package files: файловый менеджер, ограниченный списком корневых каталогов.
//
// Панель работает от root, а содержимое сайтов меняет и www-data. Поэтому каждая операция идёт
// через os.Root: даже если проверенный каталог успели подменить ссылкой, выйти за корень нельзя.
package files

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
)

const (
	trashName = ".gsp-trash" // корзина на файловой системе, отличной от data_dir
	tmpPrefix = ".gsp-tmp-"  // недописанные файлы; этот префикс пропускает и история nginx
)

type Manager struct {
	TrashDir  string // пусто — корзины нет
	UploadDir string // описания незаконченных загрузок
	MaxUpload int64

	roots atomic.Pointer[[]string] // меняется из настроек во время работы
	slots chan struct{}            // одновременно выполняемые операции
	up    uploads
}

func New(roots []string) *Manager {
	m := &Manager{MaxUpload: 4 << 30, slots: make(chan struct{}, 2)}
	m.SetRoots(roots)
	return m
}

// Roots — разрешённые каталоги.
func (m *Manager) Roots() []string { return *m.roots.Load() }

// SetRoots заменяет список разрешённых каталогов.
func (m *Manager) SetRoots(roots []string) {
	out := []string{}
	for _, r := range roots {
		if a, err := filepath.Abs(r); err == nil {
			if ev, err := filepath.EvalSymlinks(a); err == nil {
				a = ev
			}
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	m.roots.Store(&out)
}

// CheckRoot проверяет каталог, который хотят добавить к разрешённым, и возвращает его настоящий путь.
// forbidden — собственные каталоги панели: доступ к ним равен доступу ко всей панели.
func CheckRoot(p string, forbidden []string) (string, error) {
	p, err := cleanAbs(p)
	if err != nil {
		return "", err
	}
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return "", errors.New("каталог не найден")
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return "", errors.New("это не каталог")
	}
	bad := errors.New("этот каталог нельзя открыть в файловом менеджере: в нём файлы системы или самой панели")
	if p == "/etc" {
		return "", bad
	}
	for _, f := range append([]string{"/proc", "/sys", "/dev", "/run", "/boot", "/root/.ssh"}, forbidden...) {
		if f == "" {
			continue
		}
		if ev, err := filepath.EvalSymlinks(f); err == nil {
			f = ev
		}
		if within(f, p) || within(p, f) {
			return "", bad
		}
	}
	return p, nil
}

func within(root, p string) bool {
	return p == root || root == "/" || strings.HasPrefix(p, root+string(filepath.Separator))
}

// service — служебные имена панели: не показываются и недоступны через API.
func service(name string) bool { return name == trashName || strings.HasPrefix(name, tmpPrefix) }

func checkName(name string) error {
	switch {
	case name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00"):
		return errors.New("некорректное имя")
	case len(name) > 255:
		return errors.New("имя длиннее 255 байт")
	case service(name):
		return errors.New("это имя зарезервировано панелью")
	}
	return nil
}

func cleanAbs(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", errors.New("нужен абсолютный путь")
	}
	p = filepath.Clean(p)
	for _, seg := range strings.Split(p, "/") {
		if service(seg) {
			return "", errors.New("служебный каталог панели недоступен")
		}
	}
	return p, nil
}

// Resolve приводит путь к абсолютному и проверяет (включая симлинки), что он внутри разрешённого корня.
func (m *Manager) Resolve(p string) (string, error) {
	p, err := cleanAbs(p)
	if err != nil {
		return "", err
	}
	// Разрешаем симлинки по ближайшему существующему предку.
	probe, rest := p, ""
	for {
		if ev, err := filepath.EvalSymlinks(probe); err == nil {
			p = filepath.Join(ev, rest)
			break
		}
		// Ссылка есть, но не разрешается (цели нет): запись по ней ушла бы куда угодно.
		if st, err := os.Lstat(probe); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("битая символическая ссылка: можно только удалить или переименовать её")
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", errors.New("путь недоступен")
		}
		rest = filepath.Join(filepath.Base(probe), rest)
		probe = parent
	}
	if p, err = cleanAbs(p); err != nil {
		return "", err
	}
	for _, r := range m.Roots() {
		if within(r, p) {
			return p, nil
		}
	}
	return "", errors.New("путь вне разрешённых каталогов")
}

func (m *Manager) isRoot(p string) bool {
	for _, r := range m.Roots() {
		if p == r {
			return true
		}
	}
	return false
}

// resolveEntry — путь к самой записи каталога: ссылки в родителях разрешаются,
// последняя — нет, чтобы удаление и переименование не затрагивали цель ссылки.
func (m *Manager) resolveEntry(p string) (string, error) {
	p, err := cleanAbs(p)
	if err != nil {
		return "", err
	}
	if m.isRoot(p) {
		return "", errors.New("нельзя изменить корневой каталог")
	}
	dir, err := m.Resolve(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	entry := filepath.Join(dir, filepath.Base(p))
	if m.isRoot(entry) {
		return "", errors.New("нельзя изменить корневой каталог")
	}
	return entry, nil
}

// loc — место внутри открытого корня. Операции выполняются по rel относительно root.
type loc struct {
	root *os.Root
	rel  string
}

func (l loc) Close()              { _ = l.root.Close() }
func (l loc) abs() string         { return filepath.Join(l.root.Name(), l.rel) }
func (l loc) dir() loc            { return loc{l.root, filepath.Dir(l.rel)} }
func (l loc) base() string        { return filepath.Base(l.rel) }
func (l loc) join(n string) loc   { return loc{l.root, filepath.Join(l.rel, n)} }
func (l loc) with(n string) loc   { return l.dir().join(n) }
func (l loc) same(o loc) bool     { return l.abs() == o.abs() }
func (l loc) contains(o loc) bool { return within(l.abs(), o.abs()) }

func (l loc) lstat() (os.FileInfo, error) { return l.root.Lstat(l.rel) }

func (l loc) exists() bool { _, err := l.lstat(); return err == nil }

func (m *Manager) locate(abs string) (loc, error) {
	best := ""
	for _, r := range m.Roots() {
		if within(r, abs) && len(r) > len(best) {
			best = r
		}
	}
	if best == "" {
		return loc{}, errors.New("путь вне разрешённых каталогов")
	}
	rel, err := filepath.Rel(best, abs)
	if err != nil {
		return loc{}, err
	}
	root, err := os.OpenRoot(best)
	if err != nil {
		return loc{}, err
	}
	return loc{root, rel}, nil
}

// at — место с переходом по ссылкам (чтение, содержимое каталога).
func (m *Manager) at(p string) (loc, error) {
	rp, err := m.Resolve(p)
	if err != nil {
		return loc{}, err
	}
	return m.locate(rp)
}

// entry — сама запись каталога (копирование, перенос, удаление, права).
func (m *Manager) entry(p string) (loc, error) {
	rp, err := m.resolveEntry(p)
	if err != nil {
		return loc{}, err
	}
	return m.locate(rp)
}

// open открывает обычный файл или каталог, не проходя по ссылке в последнем элементе.
// O_NONBLOCK нужен, чтобы не зависнуть на именованном канале.
func (l loc) open(flag int) (*os.File, os.FileInfo, error) {
	before, err := l.lstat()
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() && !before.IsDir() {
		return nil, nil, errors.New(filepath.Base(l.rel) + ": не обычный файл и не каталог")
	}
	f, err := l.root.OpenFile(l.rel, flag|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err == nil && !os.SameFile(before, st) {
		err = errors.New(filepath.Base(l.rel) + ": файл подменили во время операции")
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, st, nil
}

// owner — владелец объекта; ok=false, если менять владельца нельзя (панель не от root).
func owner(st os.FileInfo) (uid, gid int) {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(s.Uid), int(s.Gid)
	}
	return -1, -1
}

func chown(f *os.File, uid, gid int) error {
	if os.Geteuid() != 0 {
		return nil // в тестах и при запуске не от root владелец и так текущий
	}
	return f.Chown(uid, gid)
}

// names — имена в каталоге без служебных.
func (l loc) names() ([]string, error) {
	f, _, err := l.open(os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	all, err := f.Readdirnames(-1)
	out := all[:0]
	for _, n := range all {
		if !service(n) {
			out = append(out, n)
		}
	}
	return out, err
}

// rename переносит запись между каталогами, в том числе разных корней, по открытым дескрипторам родителей.
func rename(from, to loc) error {
	a, _, err := from.dir().open(os.O_RDONLY)
	if err != nil {
		return err
	}
	defer a.Close()
	b, _, err := to.dir().open(os.O_RDONLY)
	if err != nil {
		return err
	}
	defer b.Close()
	if err := syscall.Renameat(int(a.Fd()), from.base(), int(b.Fd()), to.base()); err != nil {
		return &os.LinkError{Op: "rename", Old: from.abs(), New: to.abs(), Err: err}
	}
	return nil
}

// free — свободное место на файловой системе каталога.
func (l loc) free() (int64, error) {
	f, _, err := l.open(os.O_RDONLY)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var s syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

// mkdir создаёт каталог с владельцем родителя.
func (l loc) mkdir(mode os.FileMode) error {
	if err := l.root.Mkdir(l.rel, 0o700); err != nil {
		return err
	}
	f, _, err := l.open(os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	if p, err := l.root.Stat(filepath.Dir(l.rel)); err == nil {
		uid, gid := owner(p)
		if err := chown(f, uid, gid); err != nil {
			return err
		}
	}
	return f.Chmod(mode.Perm())
}

func (l loc) mkdirAll() error {
	if st, err := l.root.Stat(l.rel); err == nil {
		if !st.IsDir() {
			return errors.New(l.abs() + ": это не каталог")
		}
		return nil
	}
	if l.rel == "." {
		return errors.New("корневой каталог недоступен")
	}
	if err := l.dir().mkdirAll(); err != nil {
		return err
	}
	return l.mkdir(0o755)
}
