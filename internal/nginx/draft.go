package nginx

// Черновик: несколько правок файлов копятся и применяются одной транзакцией.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DraftFile — будущее содержимое одного файла. Base — отпечаток того, поверх чего правили.
type DraftFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Base    string `json:"base"`
	Who     string `json:"who"`
}

type Draft struct {
	Files []DraftFile `json:"files"`
	Time  time.Time   `json:"time"`
}

func (m *Manager) draftPath() string {
	if m.HistoryDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(m.HistoryDir), "draft.json")
}

func (m *Manager) loadDraft() (d Draft) {
	d.Files = []DraftFile{}
	if b, err := os.ReadFile(m.draftPath()); err == nil {
		_ = json.Unmarshal(b, &d)
	}
	return d
}

func (m *Manager) saveDraft(d Draft) error {
	if m.draftPath() == "" {
		return fmt.Errorf("черновик недоступен")
	}
	if len(d.Files) == 0 {
		if err := os.Remove(m.draftPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	d.Time = time.Now()
	b, _ := json.Marshal(d)
	if err := os.MkdirAll(filepath.Dir(m.draftPath()), 0o700); err != nil {
		return err
	}
	return atomicWrite(m.draftPath(), b, 0o600)
}

// Draft возвращает накопленные правки.
func (m *Manager) Draft() Draft {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadDraft()
}

func fileHash(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// DraftContent — содержимое файла с учётом черновика.
func (m *Manager) DraftContent(name string) (string, error) {
	for _, f := range m.Draft().Files {
		if f.Name == name {
			return f.Content, nil
		}
	}
	return m.ReadConf(name, false)
}

// DraftPut добавляет файл в черновик. Правка, совпавшая с текущим файлом, из черновика убирается.
func (m *Manager) DraftPut(who, name, content string) error {
	p, _, err := m.confPathOf(name)
	if err != nil {
		return err
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if len(content) > maxConfSize || strings.ContainsRune(content, 0) || strings.TrimSpace(content) == "" {
		return fmt.Errorf("файл пустой, слишком большой или содержит недопустимые символы")
	}
	if _, err := Parse(content); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.loadDraft()
	base := fileHash(p)
	kept := []DraftFile{}
	for _, f := range d.Files {
		if f.Name == name {
			base = f.Base // основа остаётся той, с которой начинали
			continue
		}
		kept = append(kept, f)
	}
	if cur, err := os.ReadFile(p); err != nil || string(cur) != content {
		kept = append(kept, DraftFile{Name: name, Content: content, Base: base, Who: who})
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })
	d.Files = kept
	return m.saveDraft(d)
}

// DraftDrop убирает один файл или, если имя пустое, весь черновик.
func (m *Manager) DraftDrop(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.loadDraft()
	kept := []DraftFile{}
	for _, f := range d.Files {
		if name != "" && f.Name != name {
			kept = append(kept, f)
		}
	}
	d.Files = kept
	return m.saveDraft(d)
}

// DraftDiff — что изменит применение черновика. Conflict: файл уже поменяли.
func (m *Manager) DraftDiff() (out []FileDiff, conflicts []string) {
	out, conflicts = []FileDiff{}, []string{}
	for _, f := range m.Draft().Files {
		p, _, err := m.confPathOf(f.Name)
		if err != nil {
			continue
		}
		cur, _ := os.ReadFile(p)
		if fileHash(p) != f.Base {
			conflicts = append(conflicts, f.Name)
		}
		out = append(out, FileDiff{Path: p, Lines: Diff(string(cur), f.Content)})
	}
	return out, conflicts
}

// ApplyDraft проверяет или применяет все правки разом.
func (m *Manager) ApplyDraft(ctx context.Context, checkOnly bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.loadDraft()
	if len(d.Files) == 0 {
		return "", fmt.Errorf("черновик пуст")
	}
	var changes []change
	for _, f := range d.Files {
		p, _, err := m.confPathOf(f.Name)
		if err != nil {
			return "", err
		}
		if fileHash(p) != f.Base {
			return "", fmt.Errorf("%s изменили после того, как вы начали правку: уберите его из черновика и внесите изменения заново", f.Name)
		}
		mode := os.FileMode(0o644)
		if st, err := os.Stat(p); err == nil {
			mode = st.Mode().Perm()
		}
		changes = append(changes, change{path: p, data: []byte(f.Content), mode: mode})
	}
	out, err := m.commit(ctx, changes, checkOnly)
	if err == nil && !checkOnly {
		err = m.saveDraft(Draft{})
	}
	return out, err
}
