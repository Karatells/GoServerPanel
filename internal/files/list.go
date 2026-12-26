package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const MaxList = 20000

type Entry struct {
	Name    string    `json:"name"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	Perm    string    `json:"perm"` // «644»
	Mod     time.Time `json:"mod"`
	User    string    `json:"user"`
	Group   string    `json:"group"`
	Link    string    `json:"link,omitempty"`   // цель символической ссылки
	Broken  bool      `json:"broken,omitempty"` // цель недоступна или вне разрешённых каталогов
	Special bool      `json:"special,omitempty"`
}

var names sync.Map // «u0», «g33» → имя

func idName(kind string, id int) string {
	key := kind + strconv.Itoa(id)
	if v, ok := names.Load(key); ok {
		return v.(string)
	}
	name := strconv.Itoa(id)
	if kind == "u" {
		if u, err := user.LookupId(name); err == nil {
			name = u.Username
		}
	} else if g, err := user.LookupGroupId(name); err == nil {
		name = g.Name
	}
	names.Store(key, name)
	return name
}

// describe описывает запись; dir — каталог, в котором она лежит.
func (m *Manager) describe(l loc, st os.FileInfo) Entry {
	uid, gid := owner(st)
	e := Entry{Name: l.base(), IsDir: st.IsDir(), Size: st.Size(), Mode: st.Mode().String(), Perm: fmt.Sprintf("%03o", st.Mode().Perm()),
		Mod: st.ModTime(), User: idName("u", uid), Group: idName("g", gid)}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		e.Link, _ = l.root.Readlink(l.rel)
		e.Broken = true
		if rp, err := m.Resolve(l.abs()); err == nil {
			if t, err := os.Stat(rp); err == nil {
				e.Broken, e.IsDir, e.Size = false, t.IsDir(), t.Size()
			}
		}
	case !st.IsDir() && !st.Mode().IsRegular():
		e.Special = true
	}
	return e
}

// List возвращает содержимое каталога; порядок задаёт интерфейс. truncated — записей больше предела.
func (m *Manager) List(p string) (out []Entry, truncated bool, err error) {
	l, err := m.at(p)
	if err != nil {
		return nil, false, err
	}
	defer l.Close()
	if st, err := l.lstat(); err != nil {
		return nil, false, err
	} else if !st.IsDir() {
		return nil, false, errors.New("это не каталог")
	}
	ns, err := l.names()
	if err != nil {
		return nil, false, err
	}
	if len(ns) > MaxList {
		ns, truncated = ns[:MaxList], true
	}
	out = make([]Entry, 0, len(ns))
	for _, n := range ns {
		c := l.join(n)
		if st, err := c.lstat(); err == nil { // файл могли удалить между чтением имён и описанием
			out = append(out, m.describe(c, st))
		}
	}
	return out, truncated, nil
}

type Info struct {
	Entry
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Files   int    `json:"files"`
	Dirs    int    `json:"dirs"`
	Partial bool   `json:"partial"` // подсчёт прерван по времени
	SHA256  string `json:"sha256,omitempty"`
}

// Stat — свойства объекта. Размер каталога считается, пока не истечёт ctx.
func (m *Manager) Stat(ctx context.Context, p string, hash bool) (Info, error) {
	l, err := m.entry(p)
	if err != nil {
		if l, err = m.at(p); err != nil { // сам разрешённый каталог
			return Info{}, err
		}
	}
	defer l.Close()
	st, err := l.lstat()
	if err != nil {
		return Info{}, err
	}
	in := Info{Entry: m.describe(l, st), Path: l.abs()}
	if in.Name == "." {
		in.Name = filepath.Base(l.root.Name())
	}
	if hash {
		f, st, err := l.open(os.O_RDONLY)
		if err != nil {
			return in, err
		}
		defer f.Close()
		if st.IsDir() {
			return in, errors.New("это каталог")
		}
		sum := sha256.New()
		if _, err := io.Copy(sum, &ctxReader{ctx, f}); err != nil {
			return in, err
		}
		in.SHA256 = hex.EncodeToString(sum.Sum(nil))
	}
	c := counter{}
	err = c.walk(ctx, l, st)
	in.Bytes, in.Files, in.Dirs, in.Partial = c.bytes, c.files, c.dirs, err != nil
	return in, nil
}

type counter struct {
	bytes       int64
	files, dirs int
	max         int // 0 — без предела
}

var errEnough = errors.New("предел подсчёта")

func (c *counter) walk(ctx context.Context, l loc, st os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.max > 0 && c.files+c.dirs >= c.max {
		return errEnough
	}
	if !st.IsDir() {
		c.files++
		if st.Mode().IsRegular() {
			c.bytes += st.Size()
		}
		return nil
	}
	c.dirs++
	ns, err := l.names()
	if err != nil {
		return nil // недоступное покажет сама операция
	}
	for _, n := range ns {
		k := l.join(n)
		if st, err := k.lstat(); err == nil {
			if err := c.walk(ctx, k, st); err != nil {
				return err
			}
		}
	}
	return nil
}

// CountUpTo — сколько объектов затронет операция, но не больше max.
func (m *Manager) CountUpTo(ctx context.Context, paths []string, max int) int {
	c := counter{max: max}
	for _, p := range paths {
		l, err := m.entry(p)
		if err != nil {
			continue
		}
		if st, err := l.lstat(); err == nil {
			_ = c.walk(ctx, l, st)
		}
		l.Close()
	}
	return c.files + c.dirs
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
