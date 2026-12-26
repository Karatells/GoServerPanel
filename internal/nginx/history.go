package nginx

// История конфигурации: снимок всех файлов nginx после каждого изменения,
// сравнение, откат и отложенное подтверждение рискованных правок.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	keepRevisions = 100
	ConfirmFor    = 60 * time.Second
)

// tree — содержимое конфигурации: путь → файл или ссылка.
type entry struct {
	Data []byte `json:"d,omitempty"`
	Link string `json:"l,omitempty"`
	Mode uint32 `json:"m,omitempty"`
}

type tree map[string]entry

// Revision — запись истории.
type Revision struct {
	ID    int       `json:"id"`
	Time  time.Time `json:"time"`
	Who   string    `json:"who"`
	What  string    `json:"what"`
	Files []string  `json:"files"` // что изменилось относительно предыдущей
	Hash  string    `json:"hash"`
}

// Pending — изменение, которое откатится, если его не подтвердить.
type Pending struct {
	Previous int       `json:"previous"`
	Current  int       `json:"current"`
	Deadline time.Time `json:"deadline"`
	What     string    `json:"what"`

	Undo []byte `json:"undo,omitempty"` // что вернуть в панели вместе с файлами
}

type noteKey struct{}

type note struct {
	who, what string
	confirm   bool
	undo      []byte
}

// WithNote подписывает изменение для истории; confirm — ждать подтверждения, если правка рискованная.
func WithNote(ctx context.Context, who, what string, confirm bool) context.Context {
	return context.WithValue(ctx, noteKey{}, note{who: who, what: what, confirm: confirm})
}

// WithUndo прикладывает данные, которые получит OnRevert, если изменение не подтвердят.
func WithUndo(ctx context.Context, undo []byte) context.Context {
	n, _ := ctx.Value(noteKey{}).(note)
	n.undo = undo
	return context.WithValue(ctx, noteKey{}, n)
}

func noteFrom(ctx context.Context) note {
	n, _ := ctx.Value(noteKey{}).(note)
	if n.who == "" {
		n.who = "панель"
	}
	return n
}

func (m *Manager) readTree() (tree, error) {
	out := tree{}
	conf := filepath.Clean(m.confDir())
	roots := []string{conf}
	for _, d := range []string{m.Cfg.NginxAvailable, m.Cfg.NginxEnabled} {
		if d != "" && !within(filepath.Clean(d), conf) {
			roots = append(roots, filepath.Clean(d))
		}
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() && d.Name() == ".gsp-trash" { // корзина файлового менеджера
				return filepath.SkipDir
			}
			// резервные копии и закрытые ключи в историю не попадают
			if d.IsDir() || strings.HasSuffix(path, ".gsp-bak") || strings.HasSuffix(path, ".key") || strings.HasSuffix(path, ".htpasswd") || strings.HasPrefix(d.Name(), ".gsp-tmp-") {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				t, err := os.Readlink(path)
				if err == nil {
					out[path] = entry{Link: t}
				}
				return nil
			}
			st, err := d.Info()
			if err != nil || !st.Mode().IsRegular() || st.Size() > maxConfSize {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(b), "PRIVATE KEY") {
				out[path] = entry{Data: b, Mode: uint32(st.Mode().Perm())}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (t tree) hash() string {
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%q %q %d\n", k, t[k].Link, len(t[k].Data))
		h.Write(t[k].Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func changed(a, b tree) []string {
	set := map[string]bool{}
	for k, v := range a {
		if w, ok := b[k]; !ok || w.Link != v.Link || string(w.Data) != string(v.Data) {
			set[k] = true
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			set[k] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *Manager) revPath(id int, ext string) string {
	return filepath.Join(m.HistoryDir, strconv.Itoa(id)+ext)
}

// Revisions возвращает историю, новые первыми.
func (m *Manager) Revisions() []Revision {
	out := []Revision{}
	ents, _ := os.ReadDir(m.HistoryDir)
	for _, e := range ents {
		id, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			continue
		}
		if r, err := m.revision(id); err == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

func (m *Manager) revision(id int) (Revision, error) {
	var r Revision
	b, err := os.ReadFile(m.revPath(id, ".json"))
	if err != nil {
		return r, fmt.Errorf("версии %d нет в истории", id)
	}
	err = json.Unmarshal(b, &r)
	return r, err
}

func (m *Manager) load(id int) (tree, error) {
	f, err := os.Open(m.revPath(id, ".gz"))
	if err != nil {
		return nil, fmt.Errorf("версии %d нет в истории", id)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var t tree
	return t, json.NewDecoder(z).Decode(&t)
}

// record добавляет снимок, если конфигурация отличается от последнего. Возвращает id последней версии.
func (m *Manager) record(who, what string) (int, error) {
	if m.HistoryDir == "" {
		return 0, nil
	}
	cur, err := m.readTree()
	if err != nil {
		return 0, err
	}
	var last Revision
	if all := m.Revisions(); len(all) > 0 {
		last = all[0]
	}
	h := cur.hash()
	if last.Hash == h {
		return last.ID, nil
	}
	var prev tree
	if last.ID > 0 {
		prev, _ = m.load(last.ID)
	}
	r := Revision{ID: last.ID + 1, Time: time.Now(), Who: who, What: what, Hash: h, Files: []string{}}
	if last.ID > 0 {
		r.Files = changed(prev, cur)
	}
	if err := os.MkdirAll(m.HistoryDir, 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(m.revPath(r.ID, ".gz"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	z := gzip.NewWriter(f)
	err = json.NewEncoder(z).Encode(cur)
	if cerr := z.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	b, _ := json.Marshal(r)
	if err := atomicWrite(m.revPath(r.ID, ".json"), b, 0o600); err != nil {
		return 0, err
	}
	for id := r.ID - keepRevisions; id > 0; id-- {
		if os.Remove(m.revPath(id, ".json")) != nil {
			break
		}
		_ = os.Remove(m.revPath(id, ".gz"))
	}
	return r.ID, nil
}

// Snapshot фиксирует изменения, сделанные в обход панели.
func (m *Manager) Snapshot() {
	m.mu.Lock()
	defer m.mu.Unlock()
	what := "изменения в обход панели"
	if len(m.Revisions()) == 0 {
		what = "начальное состояние"
	}
	_, _ = m.record("—", what)
}

// FileDiff — изменения одного файла между версиями.
type FileDiff struct {
	Path  string     `json:"path"`
	Lines []DiffLine `json:"lines"`
}

func text(e entry, ok bool) string {
	if !ok {
		return ""
	}
	if e.Link != "" {
		return "→ " + e.Link + "\n"
	}
	return string(e.Data)
}

// RevisionDiff: что изменила версия id по сравнению с предыдущей; current=true — чем текущее отличается от id.
func (m *Manager) RevisionDiff(id int, current bool) ([]FileDiff, error) {
	a, err := m.load(id)
	if err != nil {
		return nil, err
	}
	var b tree
	if current {
		if b, err = m.readTree(); err != nil {
			return nil, err
		}
	} else {
		b = a
		if a, err = m.load(id - 1); err != nil {
			a = tree{}
		}
	}
	out := []FileDiff{}
	for _, p := range changed(a, b) {
		x, okx := a[p]
		y, oky := b[p]
		out = append(out, FileDiff{Path: p, Lines: Diff(text(x, okx), text(y, oky))})
	}
	return out, nil
}

func (m *Manager) restoreChanges(id int) ([]change, error) {
	want, err := m.load(id)
	if err != nil {
		return nil, err
	}
	cur, err := m.readTree()
	if err != nil {
		return nil, err
	}
	var out []change
	for _, p := range changed(cur, want) {
		e, ok := want[p]
		if !ok {
			out = append(out, change{path: p, delete: true})
		} else {
			out = append(out, change{path: p, data: e.Data, link: e.Link, mode: os.FileMode(e.Mode)})
		}
	}
	return out, nil
}

// Restore возвращает конфигурацию к версии id (с теми же проверками, что и любое изменение).
func (m *Manager) Restore(ctx context.Context, id int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, err := m.restoreChanges(id)
	if err != nil {
		return err
	}
	if len(ch) == 0 {
		return fmt.Errorf("конфигурация уже совпадает с этой версией")
	}
	_, err = m.commit(ctx, ch, false)
	return err
}

// ---------- отложенное подтверждение ----------

// riskyDirectives — директивы, затрагивающие порты, TLS и доступ (со всеми блоками),
// и отдельно счётчик объявлений default_server.
func riskyDirectives(conf string) (all []string, defaults int) {
	f, err := Parse(conf)
	if err != nil {
		return []string{conf}, 0 // не разбирается — считаем любое изменение рискованным
	}
	var walk func([]*Node)
	walk = func(nodes []*Node) {
		for _, n := range nodes {
			switch {
			case n.Name == "listen" || n.Name == "allow" || n.Name == "deny" || strings.HasPrefix(n.Name, "ssl_") || strings.HasPrefix(n.Name, "auth_basic"),
				n.Name == "return" && n.Value() == "444":
				all = append(all, n.Name+" "+n.Value())
				if strings.Contains(n.Value(), "default_server") {
					defaults++
				}
			}
			walk(n.Block)
		}
	}
	walk(f.Nodes)
	sort.Strings(all)
	return
}

// risky: правка существующего файла меняет порты, TLS или доступ; новый файл — только
// если объявляет себя сервером по умолчанию.
func risky(before []saved, changes []change) bool {
	old := map[string]saved{}
	for _, s := range before {
		old[s.path] = s
	}
	for _, c := range changes {
		s, ok := old[c.path]
		if c.link != "" || !ok {
			continue
		}
		a, da := riskyDirectives(string(s.data))
		b, db := riskyDirectives(string(c.data))
		if s.absent {
			if db > da {
				return true
			}
		} else if strings.Join(a, "\n") != strings.Join(b, "\n") {
			return true
		}
	}
	return false
}

func (m *Manager) pendingPath() string { return filepath.Join(m.HistoryDir, "pending.json") }

// PendingChange возвращает ожидающее подтверждения изменение или nil.
func (m *Manager) PendingChange() *Pending {
	p := m.loadPending()
	if p != nil {
		p.Undo = nil // внутренние данные (в том числе хеши паролей) наружу не отдаются
	}
	return p
}

func (m *Manager) loadPending() *Pending {
	if m.HistoryDir == "" {
		return nil
	}
	b, err := os.ReadFile(m.pendingPath())
	if err != nil {
		return nil
	}
	var p Pending
	if json.Unmarshal(b, &p) != nil {
		return nil
	}
	return &p
}

func (m *Manager) startPending(p Pending) error {
	b, _ := json.Marshal(p)
	if err := atomicWrite(m.pendingPath(), b, 0o600); err != nil {
		return err
	}
	m.arm(time.Until(p.Deadline))
	return nil
}

func (m *Manager) arm(d time.Duration) {
	if m.timer != nil {
		m.timer.Stop()
	}
	m.timer = time.AfterFunc(max(d, 0), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := m.Revert(ctx, "истекло время подтверждения"); err != nil && m.Run.Log != nil {
			m.Run.Log("автооткат nginx: %v", err)
		}
	})
}

// Resume после перезапуска панели продолжает отсчёт неподтверждённого изменения.
func (m *Manager) Resume() {
	if p := m.PendingChange(); p != nil {
		m.mu.Lock()
		m.arm(time.Until(p.Deadline))
		m.mu.Unlock()
	}
}

// Confirm оставляет изменение.
func (m *Manager) Confirm() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.PendingChange() == nil {
		return fmt.Errorf("подтверждать нечего: изменение уже принято или отменено")
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	return os.Remove(m.pendingPath())
}

// Revert отменяет неподтверждённое изменение.
func (m *Manager) Revert(ctx context.Context, why string) error {
	undo, err := m.revert(ctx, why)
	// вызывается без блокировки: обработчик сам обращается к менеджеру
	if err == nil && len(undo) > 0 && m.OnRevert != nil {
		m.OnRevert(undo)
	}
	return err
}

func (m *Manager) revert(ctx context.Context, why string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.loadPending()
	if p == nil {
		return nil, nil
	}
	ch, err := m.restoreChanges(p.Previous)
	if err != nil {
		return nil, err
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	_ = os.Remove(m.pendingPath())
	if _, err = m.commit(WithNote(ctx, "—", "откат: "+why, false), ch, false); err != nil {
		return nil, err
	}
	return p.Undo, nil
}

// Compare — различия между двумя версиями.
func (m *Manager) Compare(from, to int) ([]FileDiff, error) {
	a, err := m.load(from)
	if err != nil {
		return nil, err
	}
	b, err := m.load(to)
	if err != nil {
		return nil, err
	}
	out := []FileDiff{}
	for _, p := range changed(a, b) {
		x, okx := a[p]
		y, oky := b[p]
		out = append(out, FileDiff{Path: p, Lines: Diff(text(x, okx), text(y, oky))})
	}
	return out, nil
}

// RestoreFile возвращает один файл к его состоянию в версии id.
func (m *Manager) RestoreFile(ctx context.Context, id int, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	all, err := m.restoreChanges(id)
	if err != nil {
		return err
	}
	for _, c := range all {
		if c.path == path {
			_, err = m.commit(ctx, []change{c}, false)
			return err
		}
	}
	return fmt.Errorf("файл уже совпадает с этой версией")
}
