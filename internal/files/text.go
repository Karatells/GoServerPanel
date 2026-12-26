package files

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const MaxEdit = 2 << 20

// ErrChanged — файл изменился после того, как его открыли в редакторе.
var ErrChanged = errors.New("файл изменился после открытия")

// ErrExists — имя занято.
var ErrExists = errors.New("такое имя уже есть")

func etag(st os.FileInfo) string {
	return fmt.Sprintf("%x-%x", st.ModTime().UnixNano(), st.Size())
}

func tmpName() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return tmpPrefix + hex.EncodeToString(b)
}

// Read возвращает текст в UTF-8, исходную кодировку и отпечаток версии.
func (m *Manager) Read(p string) (content, enc, tag string, err error) {
	f, st, err := m.Open(p)
	if err != nil {
		return "", "", "", err
	}
	defer f.Close()
	if st.Size() > MaxEdit {
		return "", "", "", fmt.Errorf("файл больше %d МБ — скачайте его", MaxEdit>>20)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxEdit+1))
	if err != nil {
		return "", "", "", err
	}
	content, enc, err = decodeText(b)
	return content, enc, etag(st), err
}

// Write сохраняет файл атомарно, не меняя владельца и прав. Непустой tag — отпечаток прочитанной версии.
func (m *Manager) Write(p, content, enc, tag string) (string, error) {
	data, err := encodeText(content, enc)
	if err != nil {
		return "", err
	}
	if len(data) > MaxEdit {
		return "", errors.New("слишком большой файл")
	}
	l, err := m.at(p)
	if err != nil {
		return "", err
	}
	defer l.Close()
	if tag != "" {
		if st, err := l.lstat(); err != nil || etag(st) != tag {
			return "", ErrChanged
		}
	}
	if err := put(l, bytes.NewReader(data), 0o644, nil); err != nil {
		return "", err
	}
	st, err := l.lstat()
	if err != nil {
		return "", err
	}
	return etag(st), nil
}

// put пишет данные рядом с целью и подменяет её одним переименованием: при обрыве прежний файл цел.
// Права и владелец берутся у заменяемого файла, иначе — mode и владелец каталога.
// before вызывается после записи и перед подменой.
func put(l loc, r io.Reader, mode os.FileMode, before func(*os.File) error) (err error) {
	if err := checkName(l.base()); err != nil {
		return err
	}
	src, err := l.dir().lstat()
	if err != nil {
		return err
	}
	if old, err := l.lstat(); err == nil {
		if !old.Mode().IsRegular() {
			return errors.New(l.base() + ": это не обычный файл")
		}
		src, mode = old, old.Mode()
	}
	tmp := l.with(tmpName())
	f, err := tmp.root.OpenFile(tmp.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = rename(tmp, l)
		}
		if err != nil {
			_ = tmp.root.Remove(tmp.rel)
		}
	}()
	if _, err = io.Copy(f, r); err != nil {
		return err
	}
	uid, gid := owner(src)
	if err = chown(f, uid, gid); err != nil {
		return err
	}
	if err = f.Chmod(mode.Perm()); err != nil {
		return err
	}
	if before != nil {
		return before(f)
	}
	return nil
}

// Create создаёт пустой файл; существующий не трогает.
func (m *Manager) Create(p string) error {
	l, err := m.entry(p)
	if err != nil {
		return err
	}
	defer l.Close()
	if l.exists() {
		return ErrExists
	}
	return put(l, bytes.NewReader(nil), 0o644, nil)
}

func (m *Manager) Mkdir(p string) error {
	l, err := m.entry(p)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := checkName(l.base()); err != nil {
		return err
	}
	if l.exists() {
		return ErrExists
	}
	return l.mkdir(0o755)
}

func (m *Manager) Rename(from, to string) error {
	a, err := m.entry(from)
	if err != nil {
		return err
	}
	defer a.Close()
	if err := checkName(filepath.Base(to)); err != nil {
		return err
	}
	b, err := m.entry(to)
	if err != nil {
		return err
	}
	defer b.Close()
	if a.same(b) {
		return nil
	}
	if b.exists() {
		return ErrExists
	}
	return rename(a, b)
}

func (m *Manager) Open(p string) (*os.File, os.FileInfo, error) {
	l, err := m.at(p)
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	f, st, err := l.open(os.O_RDONLY)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		f.Close()
		return nil, nil, errors.New("это каталог")
	}
	return f, st, nil
}
