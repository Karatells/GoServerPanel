package nginx

// Взятие чужого сайта под управление: файл переносится в gsp-<домен>.conf как есть (ручной конфиг).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"goserverpanel/internal/store"
)

// ForeignByPath возвращает чужой конфиг из списка ForeignSites; другие пути не принимаются.
func (m *Manager) ForeignByPath(path string) (Foreign, bool) {
	for _, f := range m.ForeignSites() {
		if f.Path == path {
			return f, true
		}
	}
	return Foreign{}, false
}

// Adoptable объясняет, почему конфиг нельзя взять под управление (nil — можно).
func (m *Manager) Adoptable(f Foreign) error {
	if f.Error != "" {
		return fmt.Errorf("конфиг не разбирается: %s", f.Error)
	}
	// в conf.d могут лежать общие настройки всего сервера
	if within(f.Path, filepath.Join(m.confDir(), "conf.d")) {
		return fmt.Errorf("файлы из conf.d не переносятся: редактируйте их на вкладке «conf.d и snippets»")
	}
	return nil
}

// Domains — имена из конфига, пригодные как домены сайта.
func (f Foreign) Domains() []string {
	out := []string{}
	for _, n := range f.Names {
		n = strings.ToLower(n)
		if DomainRe.MatchString(n) && len(n) <= 253 {
			out = append(out, n)
		}
	}
	return out
}

// Adopt создаёт файл сайта панели и отключает исходный. Исходный файл в sites-available остаётся.
func (m *Manager) Adopt(ctx context.Context, s store.Site, f Foreign) error {
	cp := m.confPath(s.Domain)
	if _, err := os.Lstat(cp); err == nil {
		return fmt.Errorf("файл %s уже существует", cp)
	}
	changes := []change{{path: cp, data: []byte(s.RawConfig), mode: 0o644}}
	entries, _ := filepath.Glob(filepath.Join(m.Cfg.NginxEnabled, "*"))
	for _, e := range entries {
		real, err := filepath.EvalSymlinks(e)
		if err == nil && real == f.Path {
			changes = append(changes, change{path: e, delete: true})
		}
	}
	if s.Enabled {
		changes = append(changes, change{path: m.linkPath(s.Domain), link: cp})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.commit(ctx, changes, false)
	return err
}
