package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxChunk — предел одной части загрузки.
const MaxChunk = 16 << 20

const uploadTTL = 24 * time.Hour

type uploads struct {
	mu   sync.Mutex
	busy map[string]bool
}

// Upload — незаконченная загрузка. Данные лежат рядом с целью, чтобы закончить одним переименованием.
type Upload struct {
	ID       string    `json:"id"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Received int64     `json:"received"`
	Decision string    `json:"decision"`
	Created  time.Time `json:"created"`
}

func (m *Manager) lockUpload(id string) (func(), error) {
	if !trashID.MatchString(id) {
		return nil, errors.New("некорректный номер загрузки")
	}
	m.up.mu.Lock()
	defer m.up.mu.Unlock()
	if m.up.busy == nil {
		m.up.busy = map[string]bool{}
	}
	if m.up.busy[id] {
		return nil, errors.New("предыдущая часть ещё записывается")
	}
	m.up.busy[id] = true
	return func() { m.up.mu.Lock(); delete(m.up.busy, id); m.up.mu.Unlock() }, nil
}

func (m *Manager) metaPath(id string) string { return filepath.Join(m.UploadDir, id+".json") }

func (m *Manager) readUpload(id string) (Upload, loc, error) {
	var u Upload
	b, err := os.ReadFile(m.metaPath(id))
	if err != nil {
		return u, loc{}, errors.New("загрузка не найдена: начните её заново")
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return u, loc{}, err
	}
	l, err := m.entry(u.Path)
	if err != nil {
		return u, l, err
	}
	st, err := l.with(tmpPrefix + id).lstat()
	if err != nil {
		l.Close()
		return u, l, errors.New("временный файл загрузки пропал: начните её заново")
	}
	u.Received = st.Size()
	return u, l, nil
}

// StartUpload готовит загрузку файла rel (можно с подкаталогами) в каталог dir.
func (m *Manager) StartUpload(dir, rel string, size int64, decision string) (Upload, *Conflict, error) {
	var u Upload
	if size < 0 || size > m.MaxUpload {
		return u, nil, fmt.Errorf("файл больше предела %d МБ (files_max_upload_mb)", m.MaxUpload>>20)
	}
	for _, seg := range strings.Split(rel, "/") {
		if err := checkName(seg); err != nil {
			return u, nil, fmt.Errorf("%s: %w", rel, err)
		}
	}
	d, err := m.dest(dir)
	if err != nil {
		return u, nil, err
	}
	defer d.Close()
	if free, err := d.free(); err == nil && size+reserve > free {
		return u, nil, fmt.Errorf("не хватает места: нужно %d МБ, свободно %d МБ", size>>20, free>>20)
	}
	if sub := filepath.Dir(rel); sub != "." {
		// через Resolve: подкаталог может оказаться ссылкой в другой разрешённый каталог
		full, err := m.Resolve(filepath.Join(d.abs(), sub))
		if err != nil {
			return u, nil, err
		}
		s, err := m.locate(full)
		if err != nil {
			return u, nil, err
		}
		err = s.mkdirAll()
		s.Close()
		if err != nil {
			return u, nil, err
		}
	}
	t, err := m.entry(filepath.Join(d.abs(), rel))
	if err != nil {
		return u, nil, err
	}
	defer t.Close()
	if old, err := t.lstat(); err == nil {
		opts := options(false, old.IsDir())
		if !allowed(opts, decision) {
			return u, &Conflict{Path: rel, Name: rel, Src: Entry{Name: t.base(), Size: size}, Dst: m.describe(t, old), Options: opts}, nil
		}
	}
	tmp := tmpName()
	u = Upload{ID: strings.TrimPrefix(tmp, tmpPrefix), Path: t.abs(), Size: size, Decision: decision, Created: time.Now()}
	if err := os.MkdirAll(m.UploadDir, 0o700); err != nil {
		return u, nil, err
	}
	b, _ := json.Marshal(u)
	if err := os.WriteFile(m.metaPath(u.ID), b, 0o600); err != nil {
		return u, nil, err
	}
	p := t.with(tmp)
	f, err := p.root.OpenFile(p.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.Remove(m.metaPath(u.ID))
		return u, nil, err
	}
	return u, nil, f.Close()
}

// UploadState — сколько уже принято; по нему браузер продолжает после обрыва.
func (m *Manager) UploadState(id string) (Upload, error) {
	unlock, err := m.lockUpload(id)
	if err != nil {
		return Upload{}, err
	}
	defer unlock()
	u, l, err := m.readUpload(id)
	if err == nil {
		l.Close()
	}
	return u, err
}

// UploadChunk дописывает часть с позиции offset. Повтор части после обрыва безопасен.
func (m *Manager) UploadChunk(id string, offset int64, r io.Reader) (int64, error) {
	unlock, err := m.lockUpload(id)
	if err != nil {
		return 0, err
	}
	defer unlock()
	u, l, err := m.readUpload(id)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	if offset < 0 || offset > u.Received {
		return u.Received, fmt.Errorf("пропущены данные: принято %d, пришло с %d", u.Received, offset)
	}
	f, _, err := l.with(tmpPrefix + id).open(os.O_WRONLY)
	if err != nil {
		return u.Received, err
	}
	defer f.Close()
	if err := f.Truncate(offset); err != nil {
		return u.Received, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	n, err := io.Copy(f, io.LimitReader(r, u.Size-offset+1))
	if err == nil && offset+n > u.Size {
		_ = f.Truncate(offset)
		return offset, errors.New("данных больше, чем заявлено")
	}
	return offset + n, err
}

// FinishUpload ставит файл на место.
func (m *Manager) FinishUpload(id, decision string) (string, *Conflict, error) {
	unlock, err := m.lockUpload(id)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	u, t, err := m.readUpload(id)
	if err != nil {
		return "", nil, err
	}
	defer t.Close()
	if u.Received != u.Size {
		return "", nil, fmt.Errorf("принято %d из %d байт", u.Received, u.Size)
	}
	if decision == "" {
		decision = u.Decision
	}
	tmp := t.with(tmpPrefix + id)
	like, err := t.dir().lstat()
	if err != nil {
		return "", nil, err
	}
	mode := os.FileMode(0o644)
	if old, err := t.lstat(); err == nil {
		opts := options(false, old.IsDir())
		switch {
		case !allowed(opts, decision):
			return "", &Conflict{Path: id, Name: t.base(), Src: Entry{Name: t.base(), Size: u.Size}, Dst: m.describe(t, old), Options: opts}, nil
		case decision == "skip":
			_ = tmp.root.Remove(tmp.rel)
			return "", nil, os.Remove(m.metaPath(id))
		case decision == "rename":
			t = freeName(t, false)
		case old.Mode().IsRegular():
			like, mode = old, old.Mode()
		}
	}
	f, _, err := tmp.open(os.O_WRONLY)
	if err != nil {
		return "", nil, err
	}
	uid, gid := owner(like)
	err = chown(f, uid, gid)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = rename(tmp, t)
	}
	if err != nil {
		return "", nil, err
	}
	return t.abs(), nil, os.Remove(m.metaPath(id))
}

func (m *Manager) CancelUpload(id string) error {
	unlock, err := m.lockUpload(id)
	if err != nil {
		return err
	}
	defer unlock()
	return m.dropUpload(id)
}

func (m *Manager) dropUpload(id string) error {
	if _, l, err := m.readUpload(id); err == nil {
		t := l.with(tmpPrefix + id)
		if t.exists() { // после сбоя здесь может остаться и каталог недоделанной распаковки
			_ = (&run{ctx: context.Background()}).remove(t)
		}
		l.Close()
	}
	return os.Remove(m.metaPath(id))
}

// CleanUploads убирает загрузки, брошенные больше суток назад.
func (m *Manager) CleanUploads() {
	ents, _ := os.ReadDir(m.UploadDir)
	for _, e := range ents {
		id := strings.TrimSuffix(e.Name(), ".json")
		unlock, err := m.lockUpload(id)
		if err != nil {
			continue
		}
		last := time.Now()
		if u, l, err := m.readUpload(id); err == nil {
			if st, err := l.with(tmpPrefix + id).lstat(); err == nil {
				last = st.ModTime()
			}
			l.Close()
		} else if last = u.Created; last.IsZero() {
			if st, err := e.Info(); err == nil {
				last = st.ModTime()
			}
		}
		if time.Since(last) > uploadTTL {
			_ = m.dropUpload(id)
		}
		unlock()
	}
}
