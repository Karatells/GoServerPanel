package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// TrashItem — удалённый объект. На диске: <корзина>/<id>/item и <корзина>/<id>/meta.json.
type TrashItem struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Path  string    `json:"path"` // прежнее место
	Time  time.Time `json:"time"`
	User  string    `json:"user"`
	IsDir bool      `json:"is_dir"`
	Size  int64     `json:"size"`
}

var trashID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (m *Manager) mainTrash() (loc, error) {
	if m.TrashDir == "" {
		return loc{}, errors.New("корзина не настроена")
	}
	if err := os.MkdirAll(m.TrashDir, 0o700); err != nil {
		return loc{}, err
	}
	root, err := os.OpenRoot(m.TrashDir)
	return loc{root, "."}, err
}

// localTrash — корзина в корне разрешённого каталога, если он на другой файловой системе.
// Каталог мог подложить владелец сайта, поэтому чужому или открытому не доверяем.
func localTrash(root *os.Root, create bool) (loc, error) {
	l := loc{root, trashName}
	if create {
		if err := root.Mkdir(trashName, 0o700); err != nil && !os.IsExist(err) {
			return l, err
		}
	}
	st, err := l.lstat()
	if err != nil {
		return l, err
	}
	if uid, _ := owner(st); !st.IsDir() || uid != os.Geteuid() || st.Mode().Perm() != 0o700 {
		return l, errors.New("каталог " + l.abs() + " создан не панелью")
	}
	return l, nil
}

// toTrash переносит объект в корзину.
func (m *Manager) toTrash(r *run, s loc, who string) error {
	st, err := s.lstat()
	if err != nil {
		return r.fail(s, err)
	}
	c := counter{}
	if err := c.walk(r.ctx, s, st); err != nil {
		return err
	}
	it := TrashItem{ID: strings.TrimPrefix(tmpName(), tmpPrefix), Name: s.base(), Path: s.abs(), Time: time.Now(), User: who, IsDir: st.IsDir(), Size: c.bytes}
	main, err := m.mainTrash()
	if err != nil {
		return err
	}
	defer main.Close()

	try := func(tr loc, move func(loc) error) error {
		box := tr.join(it.ID)
		if err := box.root.Mkdir(box.rel, 0o700); err != nil {
			return err
		}
		meta, _ := json.Marshal(it)
		err := put(box.join("meta.json"), bytes.NewReader(meta), 0o600, nil)
		if err == nil {
			err = move(box.join("item"))
		}
		if err != nil && !box.join("item").exists() {
			_ = box.root.RemoveAll(box.rel)
		}
		return err
	}
	byRename := func(t loc) error { return rename(s, t) }
	err = try(main, byRename)
	if errors.Is(err, syscall.EXDEV) {
		if l, lerr := localTrash(s.root, true); lerr == nil {
			err = try(l, byRename)
		}
	}
	if errors.Is(err, syscall.EXDEV) {
		// точка монтирования внутри разрешённого каталога: остаётся копирование
		return try(main, func(t loc) error {
			if free, ferr := main.free(); ferr == nil && c.bytes+reserve > free {
				return errors.New("в корзине не хватает места: удалите объект навсегда")
			}
			return r.transfer(s, t, true, false)
		})
	}
	if err != nil {
		return r.fail(s, err)
	}
	r.tick(0, c.files+c.dirs, s.abs())
	return nil
}

// trashes вызывает fn для каждой существующей корзины.
func (m *Manager) trashes(fn func(loc) error) error {
	if m.TrashDir != "" {
		if root, err := os.OpenRoot(m.TrashDir); err == nil {
			err = fn(loc{root, "."})
			root.Close()
			if err != nil {
				return err
			}
		}
	}
	for _, r := range m.Roots() {
		root, err := os.OpenRoot(r)
		if err != nil {
			continue
		}
		var ferr error
		if l, err := localTrash(root, false); err == nil {
			ferr = fn(l)
		}
		root.Close()
		if ferr != nil {
			return ferr
		}
	}
	return nil
}

func readMeta(box loc) (TrashItem, error) {
	var it TrashItem
	f, _, err := box.join("meta.json").open(os.O_RDONLY)
	if err != nil {
		return it, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&it)
	return it, err
}

func (m *Manager) Trash() ([]TrashItem, error) {
	out := []TrashItem{}
	err := m.trashes(func(t loc) error {
		ns, err := t.names()
		if err != nil {
			return err
		}
		for _, n := range ns {
			if !trashID.MatchString(n) {
				continue
			}
			if it, err := readMeta(t.join(n)); err == nil && t.join(n).join("item").exists() {
				it.ID = n
				out = append(out, it)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, err
}

func (m *Manager) inTrash(id string, fn func(box loc) error) error {
	if !trashID.MatchString(id) {
		return errors.New("некорректный номер")
	}
	found := false
	err := m.trashes(func(t loc) error {
		if box := t.join(id); !found && box.exists() {
			found = true
			return fn(box)
		}
		return nil
	})
	if err == nil && !found {
		return errors.New("в корзине этого объекта уже нет")
	}
	return err
}

// Restore возвращает объект на прежнее место. Если имя занято и решения нет — возвращает совпадение.
func (m *Manager) Restore(ctx context.Context, id, decision string) (*Conflict, error) {
	var conflict *Conflict
	err := m.inTrash(id, func(box loc) error {
		it, err := readMeta(box)
		if err != nil {
			return err
		}
		t, err := m.entry(it.Path)
		if err != nil {
			return err
		}
		defer t.Close()
		s := box.join("item")
		st, err := s.lstat()
		if err != nil {
			return err
		}
		if err := t.dir().mkdirAll(); err != nil {
			return err
		}
		if old, err := t.lstat(); err == nil {
			opts := options(st.IsDir(), old.IsDir())
			if !allowed(opts, decision) || decision == "skip" {
				src := m.describe(s, st)
				src.Name = it.Name
				conflict = &Conflict{Path: id, Name: it.Name, Src: src, Dst: m.describe(t, old), Options: opts}
				return nil
			}
			if decision == "rename" {
				t = freeName(t, st.IsDir())
			}
		}
		r := &run{ctx: ctx}
		if err := r.transfer(s, t, true, decision == "merge_skip"); err != nil {
			return err
		}
		if err := r.finish(io.Discard); err != nil {
			return err
		}
		if s.exists() {
			return nil // при объединении часть файлов пропущена и остаётся в корзине
		}
		return box.root.RemoveAll(box.rel)
	})
	return conflict, err
}

// Purge удаляет из корзины объект навсегда.
func (m *Manager) Purge(id string) error {
	return m.inTrash(id, func(box loc) error { return box.root.RemoveAll(box.rel) })
}

// PurgeOlder удаляет всё, что лежит дольше age; age ≤ 0 — всю корзину.
func (m *Manager) PurgeOlder(age time.Duration) (int, error) {
	list, err := m.Trash()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, it := range list {
		if age <= 0 || time.Since(it.Time) > age {
			if err := m.Purge(it.ID); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}
