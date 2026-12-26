package files

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxEntries   = 200_000 // записей в одном архиве
	maxRatio     = 200     // сильнее сжимают только «бомбы» и пустые образы
	ratioFrom    = 100 << 20
	extractSpare = 1 << 30 // столько места распаковка оставляет свободным
	nobody       = 65534
)

var errEncrypted = errors.New("архив защищён паролем: такие архивы не поддерживаются")

// ArchiveTools — программы, без которых часть форматов недоступна: имя → пакет Debian/Ubuntu.
var ArchiveTools = map[string]string{"xz": "xz-utils", "zstd": "zstd", "bzip2": "bzip2", "bsdtar": "libarchive-tools"}

// MissingTools — каких программ нет в системе.
func MissingTools() []string {
	out := []string{}
	for t := range ArchiveTools {
		if _, err := exec.LookPath(t); err != nil {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// archiveExt — форматы создания и их расширения.
var archiveExt = map[string]string{"zip": ".zip", "tar": ".tar", "tar.gz": ".tar.gz", "tar.bz2": ".tar.bz2", "tar.xz": ".tar.xz", "tar.zst": ".tar.zst", "7z": ".7z"}

// ---------- внешние программы ----------

// filter пропускает поток через программу. Чужие данные разбираются без прав: от nobody,
// с пределом памяти и без имён файлов — программа видит только стандартный ввод и вывод.
func filter(ctx context.Context, in io.Reader, name string, args ...string) (io.ReadCloser, error) {
	bin, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("нет программы %s: установите пакет %s", name, ArchiveTools[name])
	}
	if lim, err := exec.LookPath("prlimit"); err == nil {
		args = append([]string{"--as=4294967296", "--core=0", bin}, args...)
		bin = lim
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "TMPDIR=/var/tmp"}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: nobody, Gid: nobody}}
	}
	cmd.Stdin = in
	cmd.WaitDelay = 5 * time.Second
	p := &child{cmd: cmd, name: name, cancel: cancel}
	cmd.Stderr = &p.stderr
	if p.out, err = cmd.StdoutPipe(); err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return p, nil
}

type child struct {
	cmd    *exec.Cmd
	name   string
	out    io.ReadCloser
	stderr limitBuf
	cancel context.CancelFunc
	done   bool
	err    error
}

// Read вместо обычного конца отдаёт ошибку, если программа завершилась неудачно:
// иначе обрезанный поток выглядел бы целым.
func (p *child) Read(b []byte) (int, error) {
	n, err := p.out.Read(b)
	if err == io.EOF {
		if werr := p.wait(); werr != nil {
			err = werr
		}
	}
	return n, err
}

func (p *child) wait() error {
	if p.done {
		return p.err
	}
	p.done = true
	if err := p.cmd.Wait(); err != nil {
		msg := strings.TrimSpace(p.stderr.String())
		if strings.Contains(msg, "ncrypt") || strings.Contains(msg, "(null)") {
			p.err = errEncrypted
		} else {
			p.err = fmt.Errorf("%s: %s", p.name, strings.TrimSpace(msg+" "+err.Error()))
		}
	}
	return p.err
}

func (p *child) Close() error {
	p.cancel()
	if !p.done {
		_, _ = io.Copy(io.Discard, p.out)
		_ = p.wait()
	}
	return nil
}

type limitBuf struct{ bytes.Buffer }

func (b *limitBuf) Write(p []byte) (int, error) {
	if room := 2000 - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// ---------- чтение ----------

// item — запись архива. Содержимое читается только внутри обратного вызова.
type item struct {
	name  string
	dir   bool
	link  string // цель символической ссылки
	hard  string // имя записи, на которую указывает жёсткая ссылка
	other bool   // устройство, канал и прочее
	size  int64
	mode  os.FileMode
	mod   time.Time
}

// source — открытый архив.
type source struct {
	f    *os.File
	name string
	size int64
}

var cp866 = []rune("АБВГДЕЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯабвгдежзийклмноп░▒▓│┤╡╢╖╕╣║╗╝╜╛┐└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀рстуфхцчшщъыьэюяЁёЄєЇїЎў°∙·√№¤■\u00a0")

// zipName: архиваторы Windows пишут русские имена в CP866 и иногда разделяют каталоги обратной чертой.
func zipName(f *zip.File) string {
	s := f.Name
	if !utf8.ValidString(s) {
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] < 0x80 {
				b.WriteByte(s[i])
			} else {
				b.WriteRune(cp866[s[i]-0x80])
			}
		}
		s = b.String()
	}
	return strings.ReplaceAll(s, `\`, "/")
}

// walk вызывает fn для каждой записи по порядку. Размер одиночного сжатого файла заранее неизвестен.
func (s source) walk(ctx context.Context, fn func(item, io.Reader) error) error {
	head := make([]byte, 512)
	n, _ := s.f.ReadAt(head, 0)
	head = head[:n]
	has := func(sig string) bool { return bytes.HasPrefix(head, []byte(sig)) }
	raw := &ctxReader{ctx, io.NewSectionReader(s.f, 0, s.size)}
	stream := func(r io.Reader, err error) error {
		if err != nil {
			return err
		}
		if c, ok := r.(io.Closer); ok {
			defer c.Close()
		}
		return s.stream(ctx, r, fn)
	}
	child := func(name string, args ...string) error {
		if _, err := s.f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		r, err := filter(ctx, s.f, name, args...) // сам файл, а не канал: 7z нужен произвольный доступ
		if err != nil {
			return err
		}
		return stream(r, nil)
	}
	switch {
	case has("PK\x03\x04"), has("PK\x05\x06"):
		return s.zip(ctx, fn)
	case has("\x1f\x8b"):
		r, err := gzip.NewReader(bufio.NewReaderSize(raw, 1<<16))
		return stream(r, err)
	case has("BZh"):
		return stream(bzip2.NewReader(bufio.NewReaderSize(raw, 1<<16)), nil)
	case has("\xfd7zXZ\x00"):
		return child("xz", "-dc")
	case has("\x28\xb5\x2f\xfd"):
		return child("zstd", "-dcq", "--long=31")
	case has("7z\xbc\xaf\x27\x1c"), has("Rar!\x1a\x07"):
		s.name = "" // внутри всегда TAR, одиночным файлом поток не бывает
		return child("bsdtar", "-cf", "-", "--format", "pax", "@-")
	case isTar(head):
		return s.tar(ctx, raw, fn)
	}
	return errors.New("это не архив или его формат не поддерживается")
}

func isTar(head []byte) bool { return len(head) >= 262 && string(head[257:262]) == "ustar" }

// stream разбирает распакованный поток: внутри либо TAR, либо один файл (dump.sql.gz).
func (s source) stream(ctx context.Context, r io.Reader, fn func(item, io.Reader) error) error {
	b := bufio.NewReaderSize(r, 1<<16)
	head, err := b.Peek(512)
	if err != nil && err != io.EOF {
		return err
	}
	if isTar(head) {
		if err := s.tar(ctx, b, fn); err != nil {
			return err
		}
		_, err := io.Copy(io.Discard, io.LimitReader(b, 1<<20)) // дочитать, чтобы проверить контрольную сумму
		return err
	}
	if s.name == "" {
		if _, err := io.Copy(io.Discard, io.LimitReader(b, 1<<20)); err != nil {
			return err // причина от самой программы: например, архив зашифрован
		}
		return errors.New("архив пуст или повреждён")
	}
	name := strings.TrimSuffix(s.name, filepath.Ext(s.name))
	if name == "" {
		name = "файл"
	}
	return fn(item{name: name, size: -1, mode: 0o644, mod: time.Now()}, b)
}

func (s source) tar(ctx context.Context, r io.Reader, fn func(item, io.Reader) error) error {
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if errors.Is(err, errEncrypted) || ctx.Err() != nil {
			return errors.Join(ctx.Err(), err)
		}
		if err != nil {
			return fmt.Errorf("архив повреждён: %w", err)
		}
		it := item{name: h.Name, size: h.Size, mode: os.FileMode(h.Mode).Perm(), mod: h.ModTime}
		switch h.Typeflag {
		case tar.TypeReg:
		case tar.TypeDir:
			it.dir = true
		case tar.TypeSymlink:
			it.link = h.Linkname
		case tar.TypeLink:
			it.hard = h.Linkname
		case tar.TypeXGlobalHeader:
			continue
		default:
			it.other = true
		}
		if err := fn(it, t); err != nil {
			return err
		}
	}
}

func (s source) zip(ctx context.Context, fn func(item, io.Reader) error) error {
	z, err := zip.NewReader(s.f, s.size)
	if err != nil {
		return fmt.Errorf("архив повреждён: %w", err)
	}
	for _, f := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		m := f.Mode()
		it := item{name: zipName(f), size: int64(f.UncompressedSize64), mode: m.Perm(), mod: f.Modified}
		it.dir = m.IsDir() || strings.HasSuffix(it.name, "/")
		it.other = !it.dir && m&(os.ModeType&^os.ModeSymlink) != 0
		if it.dir || it.other {
			if err := fn(it, nil); err != nil {
				return err
			}
			continue
		}
		if f.Flags&1 != 0 {
			return errEncrypted
		}
		r := &lazyZip{f: f}
		if m&os.ModeSymlink != 0 {
			b, err := io.ReadAll(io.LimitReader(r, 4096))
			r.Close()
			if err != nil {
				return err
			}
			it.link = string(b)
			if err := fn(it, nil); err != nil {
				return err
			}
			continue
		}
		err := fn(it, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// lazyZip открывает запись при первом чтении: просмотру списка содержимое не нужно.
type lazyZip struct {
	f *zip.File
	r io.ReadCloser
}

func (l *lazyZip) Read(b []byte) (int, error) {
	if l.r == nil {
		r, err := l.f.Open()
		if err != nil {
			return 0, err
		}
		l.r = r
	}
	return l.r.Read(b)
}

func (l *lazyZip) Close() {
	if l.r != nil {
		l.r.Close()
	}
}

func (m *Manager) openArchive(p string) (source, func(), error) {
	l, err := m.at(p)
	if err != nil {
		return source{}, nil, err
	}
	f, st, err := l.open(os.O_RDONLY)
	l.Close()
	if err != nil {
		return source{}, nil, err
	}
	if st.IsDir() {
		f.Close()
		return source{}, nil, errors.New("это каталог, а не архив")
	}
	return source{f, filepath.Base(p), st.Size()}, func() { f.Close() }, nil
}

// innerName приводит имя записи к виду «a/b/c». Пустая строка — сам корень архива.
func innerName(s string) (string, error) {
	if strings.HasPrefix(s, "/") {
		return "", errors.New("абсолютный путь")
	}
	var out []string
	for _, seg := range strings.Split(strings.ToValidUTF8(s, "_"), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if err := checkName(seg); err != nil {
			return "", err
		}
		out = append(out, seg)
	}
	return strings.Join(out, "/"), nil
}

// ArchiveEntry — строка просмотра архива.
type ArchiveEntry struct {
	Name string    `json:"name"`
	Dir  bool      `json:"is_dir"`
	Size int64     `json:"size"` // −1 — неизвестен до распаковки
	Mod  time.Time `json:"mod"`
	Link string    `json:"link,omitempty"`
}

// ListArchive читает оглавление. Поток приходится распаковывать целиком, поэтому по истечении
// времени возвращается то, что успели прочитать.
func (m *Manager) ListArchive(ctx context.Context, p string) (list []ArchiveEntry, partial bool, err error) {
	s, done, err := m.openArchive(p)
	if err != nil {
		return nil, false, err
	}
	defer done()
	list = []ArchiveEntry{}
	stop := errors.New("достаточно")
	err = s.walk(ctx, func(it item, _ io.Reader) error {
		if len(list) >= MaxList {
			return stop
		}
		name, err := innerName(it.name)
		if err != nil || name == "" || it.other {
			return nil
		}
		list = append(list, ArchiveEntry{name, it.dir, it.size, it.mod, it.link})
		return nil
	})
	if err != nil && (err == stop || ctx.Err() == context.DeadlineExceeded) {
		return list, true, nil
	}
	return list, false, err
}

// ---------- распаковка ----------

// extractor пишет во временный каталог рядом с назначением: недоделанное не попадает на сайт.
type extractor struct {
	r        *run
	tmp      loc
	uid, gid int
	in, max  int64 // размер архива и предел распакованного
	trust    bool
	out      int64
	n        int
	links    []item
	base     string
	pick     []string
}

func (x *extractor) bad(name string, err error) {
	if x.r.nerr++; len(x.r.errs) < 50 {
		x.r.errs = append(x.r.errs, name+": "+err.Error())
	}
}

func (x *extractor) picked(name string) (string, bool) {
	if len(x.pick) > 0 {
		ok := false
		for _, p := range x.pick {
			ok = ok || within(p, name)
		}
		if !ok {
			return "", false
		}
	}
	if x.base != "" {
		return strings.TrimPrefix(strings.TrimPrefix(name, x.base), "/"), within(x.base, name)
	}
	return name, true
}

func (x *extractor) dirs(l loc) error {
	if st, err := l.lstat(); err == nil {
		if st.IsDir() {
			return nil
		}
		return errors.New("на месте каталога файл")
	}
	if err := x.dirs(l.dir()); err != nil {
		return err
	}
	return l.mkdir(0o755) // временный каталог уже принадлежит нужному владельцу
}

func (x *extractor) add(it item, r io.Reader) error {
	if err := x.r.ctx.Err(); err != nil {
		return err
	}
	if x.n++; x.n > maxEntries {
		return fmt.Errorf("в архиве больше %d записей", maxEntries)
	}
	full, err := innerName(it.name)
	if err != nil {
		x.bad(it.name, err)
		return nil
	}
	name, ok := x.picked(full)
	if !ok || name == "" {
		return nil
	}
	x.r.tick(0, 1, name)
	t := x.tmp.join(name)
	switch {
	case it.other:
		x.bad(name, errors.New("устройства и каналы не распаковываются"))
		return nil
	case it.dir:
		err = x.dirs(t)
	case it.link != "":
		it.name = name
		x.links = append(x.links, it) // после всех файлов: сквозь ссылку ничего не запишется
		err = x.dirs(t.dir())
	case it.hard != "":
		err = x.copyHard(it, t)
	default:
		err = x.file(t, it, r)
	}
	if err == nil {
		return nil
	}
	var fe fatal
	if errors.As(err, &fe) {
		return fe.error
	}
	for _, stop := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS} {
		if errors.Is(err, stop) {
			return err
		}
	}
	x.bad(name, err)
	return nil
}

// fatal — ошибка самого архива или предела: дальше распаковывать нельзя.
type fatal struct{ error }

func (x *extractor) copyHard(it item, t loc) error {
	target, err := innerName(it.hard)
	if err != nil {
		return err
	}
	target, ok := x.picked(target)
	if !ok || target == "" {
		return errors.New("жёсткая ссылка на файл, который не распаковывается")
	}
	f, st, err := x.tmp.join(target).open(os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	if st.IsDir() {
		return errors.New("жёсткая ссылка на каталог")
	}
	it.mode, it.mod = st.Mode(), st.ModTime()
	return x.file(t, it, f)
}

func (x *extractor) file(t loc, it item, r io.Reader) error {
	if err := x.dirs(t.dir()); err != nil {
		return err
	}
	if old, err := t.lstat(); err == nil {
		if old.IsDir() {
			return errors.New("на месте файла каталог")
		}
		if err := t.root.Remove(t.rel); err != nil { // повтор имени: верна последняя запись
			return err
		}
	}
	f, err := t.root.OpenFile(t.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, &guardReader{x, r}); err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return err // не записалось на диск
		}
		return fatal{fmt.Errorf("%s: %w", it.name, err)}
	}
	if err := chown(f, x.uid, x.gid); err != nil {
		return err
	}
	if err := f.Chmod(it.mode.Perm()&^0o022 | 0o600); err != nil {
		return err
	}
	if it.mod.Unix() > 0 {
		tv := syscall.NsecToTimeval(it.mod.UnixNano())
		_ = syscall.Futimes(int(f.Fd()), []syscall.Timeval{tv, tv})
	}
	return nil
}

// guardReader считает записанное на самом деле: размеру в заголовке верить нельзя.
type guardReader struct {
	x *extractor
	r io.Reader
}

func (g *guardReader) Read(b []byte) (int, error) {
	x := g.x
	if err := x.r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := g.r.Read(b)
	x.out += int64(n)
	if x.out > x.max {
		return n, fmt.Errorf("не хватает места: распаковано уже %d МБ, а оставить свободным нужно не меньше %d МБ", x.out>>20, extractSpare>>20)
	}
	if !x.trust && x.out > ratioFrom && x.out/max(x.in, 1) > maxRatio {
		return n, fmt.Errorf("содержимое больше архива в %d с лишним раз, это похоже на «архивную бомбу». Если архив надёжный, распакуйте его с отметкой «Доверяю архиву»", maxRatio)
	}
	x.r.tick(int64(n), 0, "")
	return n, err
}

// safeLink: цель должна оставаться внутри распакованного. «..» допустимы только в начале:
// иначе цепочка из двух ссылок выводит наружу, хотя каждая по отдельности выглядит безобидно.
func safeLink(name, target string) error {
	bad := errors.New("ссылка ведёт за пределы архива: " + target)
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0) {
		return bad
	}
	up, down := 0, false
	for _, seg := range strings.Split(target, "/") {
		switch seg {
		case "", ".":
		case "..":
			if down {
				return bad
			}
			up++
		default:
			down = true
		}
	}
	if up > strings.Count(name, "/") {
		return bad
	}
	return nil
}

func (m *Manager) extract(r *run, op Op) error {
	for _, p := range op.Paths {
		if err := m.extractOne(r, op, p); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
	}
	return nil
}

func (m *Manager) extractOne(r *run, op Op, p string) error {
	s, done, err := m.openArchive(p)
	if err != nil {
		return err
	}
	defer done()
	d, err := m.dest(op.Dest)
	if err != nil {
		return err
	}
	defer d.Close()
	st, err := d.lstat()
	if err != nil {
		return err
	}
	free, err := d.free()
	if err != nil {
		return err
	}
	if free <= extractSpare {
		return fmt.Errorf("свободно только %d МБ: после распаковки должно оставаться не меньше %d МБ", free>>20, extractSpare>>20)
	}
	tmp, drop, err := m.workDir(d)
	if err != nil {
		return err
	}
	defer drop()
	x := &extractor{r: r, tmp: tmp, in: s.size, max: free - extractSpare, trust: op.Trust, base: op.Base, pick: op.Items}
	x.uid, x.gid = owner(st)
	if err := s.walk(r.ctx, x.add); err != nil {
		if e := r.ctx.Err(); e != nil {
			return e
		}
		return err
	}
	for _, l := range x.links {
		t := tmp.join(l.name)
		err := safeLink(l.name, l.link)
		if err == nil {
			err = t.root.Symlink(l.link, t.rel)
		}
		if err == nil && os.Geteuid() == 0 {
			err = t.root.Lchown(t.rel, x.uid, x.gid)
		}
		if err != nil {
			x.bad(l.name, err)
		}
	}
	top, err := tmp.names()
	if err != nil {
		return err
	}
	if len(top) == 0 {
		return errors.New("распаковывать нечего")
	}
	sort.Strings(top)
	place := func(from, to loc, dir bool) error {
		if to.exists() && op.Exists == "rename" {
			to = freeName(to, dir)
		}
		return r.transfer(from, to, true, op.Exists == "merge_skip")
	}
	if op.Name == "" {
		for _, n := range top {
			f := tmp.join(n)
			st, err := f.lstat()
			if err != nil {
				return err
			}
			if err := place(f, d.join(n), st.IsDir()); err != nil {
				return err
			}
		}
		return nil
	}
	from := tmp
	name := op.Name
	if len(op.Paths) > 1 {
		name = ArchiveStem(filepath.Base(p))
	}
	// site.zip с единственным каталогом site не должен превратиться в site/site
	if len(top) == 1 && top[0] == name {
		if st, err := tmp.join(name).lstat(); err == nil && st.IsDir() {
			from = tmp.join(name)
		}
	}
	return place(from, d.join(name), true)
}

// ArchiveStem — имя без расширения архива.
func ArchiveStem(name string) string {
	s := strings.TrimSuffix(name, filepath.Ext(name))
	if e := filepath.Ext(s); strings.EqualFold(e, ".tar") {
		s = strings.TrimSuffix(s, e)
	}
	if checkName(s) != nil {
		return "архив"
	}
	return s
}

// workDir создаёт временный каталог рядом с назначением. Запись о нём позволяет убрать его после сбоя панели.
func (m *Manager) workDir(d loc) (loc, func(), error) {
	name := tmpName()
	id := strings.TrimPrefix(name, tmpPrefix)
	if err := os.MkdirAll(m.UploadDir, 0o700); err != nil {
		return loc{}, nil, err
	}
	b, _ := json.Marshal(Upload{ID: id, Path: d.join("x").abs(), Size: -1, Created: time.Now()})
	if err := os.WriteFile(m.metaPath(id), b, 0o600); err != nil {
		return loc{}, nil, err
	}
	t := d.join(name)
	drop := func() {
		if t.exists() {
			_ = (&run{ctx: context.Background()}).remove(t)
		}
		_ = os.Remove(m.metaPath(id))
	}
	if err := t.mkdir(0o755); err != nil {
		drop()
		return loc{}, nil, err
	}
	return t, drop, nil
}

// ---------- создание ----------

func (m *Manager) checkArchive(op *Op) ([]Conflict, error) {
	ext, ok := archiveExt[op.Format]
	if !ok {
		return nil, errors.New("неизвестный формат архива")
	}
	if !strings.HasSuffix(strings.ToLower(op.Name), ext) {
		op.Name += ext
	}
	if err := checkName(op.Name); err != nil {
		return nil, err
	}
	for _, e := range op.Exclude {
		if _, err := path.Match(e, "x"); err != nil {
			return nil, errors.New("некорректное исключение: " + e)
		}
	}
	if err := m.CheckPaths(op.Paths); err != nil {
		return nil, err
	}
	d, err := m.dest(op.Dest)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	t := d.join(op.Name)
	st, err := t.lstat()
	if err != nil {
		return nil, nil
	}
	opts := options(false, st.IsDir())
	if allowed(opts, op.Decisions[t.abs()]) {
		return nil, nil
	}
	return []Conflict{{Path: t.abs(), Name: op.Name, Src: Entry{Name: op.Name}, Dst: m.describe(t, st), Options: opts}}, nil
}

func (m *Manager) checkExtract(op *Op) error {
	switch op.Exists {
	case "":
		op.Exists = "rename"
	case "merge", "merge_skip", "rename":
	default:
		return errors.New("неизвестное решение для занятых имён")
	}
	if op.Name != "" {
		if err := checkName(op.Name); err != nil {
			return err
		}
	}
	if len(op.Paths) > 1 && (len(op.Items) > 0 || op.Base != "") {
		return errors.New("выборочно распаковывается только один архив")
	}
	d, err := m.dest(op.Dest)
	if err != nil {
		return err
	}
	d.Close()
	return m.CheckPaths(op.Paths)
}

func (m *Manager) archive(r *run, op Op) error {
	d, err := m.dest(op.Dest)
	if err != nil {
		return err
	}
	defer d.Close()
	t := d.join(op.Name)
	if t.exists() {
		switch op.Decisions[t.abs()] {
		case "replace":
		case "rename":
			t = freeName(t, false)
		case "skip":
			r.skipped++
			return nil
		default:
			return ErrExists
		}
	}
	c := counter{}
	for _, p := range op.Paths {
		l, err := m.entry(p)
		if err != nil {
			return err
		}
		if st, err := l.lstat(); err == nil {
			err = c.walk(r.ctx, l, st)
			if err != nil {
				l.Close()
				return err
			}
		}
		l.Close()
	}
	r.p.Total = c.bytes
	pr, pw := io.Pipe()
	defer pr.Close() // если запись оборвалась, упаковщик не должен ждать вечно
	lost := make(chan []string, 1)
	k := &packer{m: m, ctx: r.ctx, exclude: op.Exclude, self: t.abs(), onRead: func(n int64, name string) {
		r.tick(n, 0, name)
	}}
	go func() {
		err := k.pack(pw, op)
		lost <- k.lost
		pw.CloseWithError(err)
	}()
	err = put(t, &spaceReader{r: pr, l: d}, 0o644, func(f *os.File) error {
		if op.Format == "7z" {
			return trim7z(f)
		}
		return nil
	})
	if err != nil {
		pr.CloseWithError(err)
	}
	for _, e := range <-lost {
		if r.nerr++; len(r.errs) < 50 {
			r.errs = append(r.errs, "не вошло в архив: "+e)
		}
	}
	return err
}

// spaceReader не даёт архиву занять весь диск.
type spaceReader struct {
	r io.Reader
	l loc
	n int64
}

func (s *spaceReader) Read(b []byte) (int, error) {
	if s.n <= 0 {
		if free, err := s.l.free(); err == nil && free < reserve*2 {
			return 0, syscall.ENOSPC
		}
		s.n = reserve
	}
	n, err := s.r.Read(b)
	s.n -= int64(n)
	return n, err
}

// trim7z отрезает нули, которыми bsdtar дополняет вывод в канал: 7-Zip ругается на лишние данные.
func trim7z(f *os.File) error {
	h := make([]byte, 32)
	r, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := r.ReadAt(h, 0); err != nil {
		return err
	}
	size := 32 + binary.LittleEndian.Uint64(h[12:]) + binary.LittleEndian.Uint64(h[20:])
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if size > uint64(st.Size()) {
		return errors.New("архив 7z записан не полностью")
	}
	return f.Truncate(int64(size))
}

// packer обходит выбранное и пишет его в архив.
type packer struct {
	m       *Manager
	ctx     context.Context
	exclude []string
	self    string // сам создаваемый архив
	onRead  func(int64, string)
	lost    []string
}

// sink — получатель записей: ZIP или TAR. r == nil для каталогов и ссылок.
type sink interface {
	put(name string, st os.FileInfo, link string, r io.Reader) error
	Close() error
}

func (k *packer) pack(w io.Writer, op Op) error {
	level := op.Level
	if level < 1 || level > 9 {
		level = 6
	}
	n := fmt.Sprint(level)
	if op.Format == "zip" {
		return k.run(newZipSink(w, level), op.Paths)
	}
	if op.Format == "tar" {
		return k.run(tarSink{tar.NewWriter(w)}, op.Paths)
	}
	if op.Format == "tar.gz" {
		g, err := gzip.NewWriterLevel(w, level)
		if err != nil {
			return err
		}
		if err := k.run(tarSink{tar.NewWriter(g)}, op.Paths); err != nil {
			return err
		}
		return g.Close()
	}
	var cmd []string
	switch op.Format {
	case "tar.bz2":
		cmd = []string{"bzip2", "-c", "-" + n}
	case "tar.xz":
		cmd = []string{"xz", "-c", "-" + n}
	case "tar.zst":
		cmd = []string{"zstd", "-cq", "-" + fmt.Sprint(level*2)}
	case "7z":
		cmd = []string{"bsdtar", "-cf", "-", "--format", "7zip", "--options", "7zip:compression-level=" + n, "@-"}
	default:
		return errors.New("неизвестный формат архива")
	}
	pr, pw := io.Pipe()
	out, err := filter(k.ctx, pr, cmd[0], cmd[1:]...)
	if err != nil {
		return err
	}
	res := make(chan error, 1)
	go func() {
		err := k.run(tarSink{tar.NewWriter(pw)}, op.Paths)
		pw.CloseWithError(err)
		res <- err
	}()
	_, err = io.Copy(w, out)
	pr.CloseWithError(io.ErrClosedPipe)
	out.Close()
	if perr := <-res; perr != nil && !errors.Is(perr, io.ErrClosedPipe) {
		return perr // причина в исходных файлах, а не в программе сжатия
	}
	return err
}

func (k *packer) run(s sink, paths []string) error {
	for _, p := range paths {
		l, err := k.m.entry(p)
		if err != nil {
			return err
		}
		err = k.add(s, l, l.base())
		l.Close()
		if err != nil {
			return err
		}
	}
	return s.Close()
}

func (k *packer) excluded(name string) bool {
	for _, e := range k.exclude {
		if ok, _ := path.Match(e, path.Base(name)); ok {
			return true
		}
		if ok, _ := path.Match(e, name); ok {
			return true
		}
	}
	return false
}

func (k *packer) miss(name string, why any) error {
	k.lost = append(k.lost, fmt.Sprintf("%s: %v", name, why))
	return nil
}

func (k *packer) add(s sink, l loc, name string) error {
	if err := k.ctx.Err(); err != nil {
		return err
	}
	if k.excluded(name) || l.abs() == k.self {
		return nil
	}
	st, err := l.lstat()
	if err != nil {
		return k.miss(name, err)
	}
	if k.onRead != nil {
		k.onRead(0, l.abs())
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		target, err := l.root.Readlink(l.rel)
		if err != nil {
			return k.miss(name, err)
		}
		if err := s.put(name, st, target, nil); err != nil {
			return err
		}
		return nil
	case st.IsDir():
		if err := s.put(name+"/", st, "", nil); err != nil {
			return err
		}
		ns, err := l.names()
		if err != nil {
			_ = k.miss(name, err)
		}
		sort.Strings(ns)
		for _, n := range ns {
			if err := k.add(s, l.join(n), name+"/"+n); err != nil {
				return err
			}
		}
		return nil
	case !st.Mode().IsRegular():
		return k.miss(name, "не обычный файл")
	}
	f, st, err := l.open(os.O_RDONLY)
	if err != nil {
		return k.miss(name, err)
	}
	defer f.Close()
	// ровно столько, сколько обещано в заголовке: журнал может расти во время упаковки
	r := &padReader{r: &packReader{k, f}, left: st.Size()}
	if err := s.put(name, st, "", r); err != nil {
		return err
	}
	if r.short {
		_ = k.miss(name, "файл уменьшился во время упаковки, конец заполнен нулями")
	}
	return nil
}

type packReader struct {
	k *packer
	f *os.File
}

func (p *packReader) Read(b []byte) (int, error) {
	if err := p.k.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.f.Read(b)
	if p.k.onRead != nil {
		p.k.onRead(int64(n), "")
	}
	return n, err
}

type padReader struct {
	r     io.Reader
	left  int64
	short bool
}

func (p *padReader) Read(b []byte) (int, error) {
	if p.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > p.left {
		b = b[:p.left]
	}
	n, err := 0, error(io.EOF)
	if !p.short {
		n, err = p.r.Read(b)
	}
	if n == 0 && err == io.EOF {
		p.short = true
		clear(b)
		n, err = len(b), nil
	}
	p.left -= int64(n)
	if err == io.EOF {
		err = nil
	}
	return n, err
}

type tarSink struct{ w *tar.Writer }

func (t tarSink) Close() error { return t.w.Close() }

func (t tarSink) put(name string, st os.FileInfo, link string, r io.Reader) error {
	h, err := tar.FileInfoHeader(st, link)
	if err != nil {
		return err
	}
	h.Name = name
	if err := t.w.WriteHeader(h); err != nil || r == nil {
		return err
	}
	_, err = io.Copy(t.w, r)
	return err
}

type zipSink struct{ *zip.Writer }

func newZipSink(w io.Writer, level int) zipSink {
	z := zip.NewWriter(w)
	z.RegisterCompressor(zip.Deflate, func(o io.Writer) (io.WriteCloser, error) { return flate.NewWriter(o, level) })
	return zipSink{z}
}

// уже сжатые форматы повторно не сжимаются
var packed = map[string]bool{".zip": true, ".gz": true, ".bz2": true, ".xz": true, ".zst": true, ".7z": true, ".rar": true,
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".mp3": true, ".mp4": true, ".webm": true, ".woff2": true, ".pdf": true}

func (z zipSink) put(name string, st os.FileInfo, link string, r io.Reader) error {
	h, err := zip.FileInfoHeader(st)
	if err != nil {
		return err
	}
	h.Name = name
	if link != "" {
		r = strings.NewReader(link)
	} else if r != nil && !packed[strings.ToLower(path.Ext(name))] {
		h.Method = zip.Deflate
	}
	out, err := z.CreateHeader(h)
	if err != nil || r == nil {
		return err
	}
	_, err = io.Copy(out, r)
	return err
}
