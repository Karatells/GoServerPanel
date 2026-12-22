package php

// Отдельный пул PHP-FPM для сайта: свой сокет, лимиты, open_basedir и каталог сессий.

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"goserverpanel/internal/execx"
)

// Pool — параметры пула. ID — идентификатор сайта (hex).
type Pool struct {
	ID            string
	Domain        string
	Base          []string // каталоги, доступные скриптам
	MaxChildren   int
	MemoryLimit   string
	MaxExecution  int
	UploadMax     string
	DisplayErrors bool
}

func (m *Manager) stateDir(id string) string {
	base := m.StateDir
	if base == "" {
		base = "/var/lib/php/gsp"
	}
	return filepath.Join(base, id)
}

func (m *Manager) poolFile(ver, id string) string {
	return filepath.Join(m.Cfg.PHPEtcDir, ver, "fpm", "pool.d", "gsp-"+id+".conf")
}

// PoolSocket — сокет отдельного пула.
func (m *Manager) PoolSocket(ver, id string) string {
	return filepath.Join(m.Cfg.PHPSocketDir, "php"+ver+"-gsp-"+id+".sock")
}

func (m *Manager) renderPool(ver string, p Pool) string {
	state := m.stateDir(p.ID)
	u := m.Cfg.WebUser
	var b strings.Builder
	line := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	line("; Managed by GoServerPanel: %s. Ручные правки будут перезаписаны.", p.Domain)
	line("[gsp-%s]", p.ID)
	line("user = %s", u)
	line("group = %s", u)
	line("listen = %s", m.PoolSocket(ver, p.ID))
	line("listen.owner = %s", u)
	line("listen.group = %s", u)
	line("listen.mode = 0660")
	line("pm = ondemand")
	line("pm.max_children = %d", p.MaxChildren)
	line("pm.process_idle_timeout = 30s")
	line("pm.max_requests = 500")
	line("php_admin_value[open_basedir] = %s", strings.Join(append(append([]string{}, p.Base...), state, "/usr/share/php"), ":"))
	line("php_admin_value[session.save_path] = %s", filepath.Join(state, "sessions"))
	line("php_admin_value[upload_tmp_dir] = %s", filepath.Join(state, "tmp"))
	line("php_admin_value[sys_temp_dir] = %s", filepath.Join(state, "tmp"))
	line("php_admin_value[session.gc_probability] = 1")
	line("php_admin_value[session.gc_divisor] = 100")
	if p.MemoryLimit != "" {
		line("php_admin_value[memory_limit] = %s", p.MemoryLimit)
	}
	if p.MaxExecution > 0 {
		line("php_admin_value[max_execution_time] = %d", p.MaxExecution)
		line("request_terminate_timeout = %ds", p.MaxExecution+30)
	}
	if p.UploadMax != "" {
		line("php_admin_value[upload_max_filesize] = %s", p.UploadMax)
		line("php_admin_value[post_max_size] = %s", p.UploadMax)
	}
	if p.DisplayErrors {
		line("php_flag[display_errors] = on")
	} else {
		line("php_admin_flag[display_errors] = off")
	}
	return b.String()
}

func (m *Manager) makeState(id string) error {
	if m.Run.DryRun {
		return nil
	}
	u, err := user.Lookup(m.Cfg.WebUser)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	state := m.stateDir(id)
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		return err
	}
	for _, d := range []string{state, filepath.Join(state, "sessions"), filepath.Join(state, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chown(d, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

// applyFPM проверяет конфигурацию PHP-FPM и перечитывает её.
func (m *Manager) applyFPM(ctx context.Context, ver string) error {
	if m.Run.DryRun {
		return nil
	}
	if out, err := m.Run.Do(ctx, execx.Opts{}, "php-fpm"+ver, "-t"); err != nil {
		return fmt.Errorf("php-fpm%s -t: %w: %s", ver, err, strings.TrimSpace(out))
	}
	if out, err := m.Run.Do(ctx, execx.Opts{}, "systemctl", "reload", "php"+ver+"-fpm"); err != nil {
		return fmt.Errorf("перезагрузка php%s-fpm: %w: %s", ver, err, strings.TrimSpace(out))
	}
	return nil
}

// EnsurePool создаёт или обновляет пул. restore возвращает всё как было.
func (m *Manager) EnsurePool(ctx context.Context, ver string, p Pool) (restore func(context.Context), err error) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	path := m.poolFile(ver, p.ID)
	old, readErr := os.ReadFile(path)
	next := m.renderPool(ver, p)
	if readErr == nil && string(old) == next {
		return func(context.Context) {}, nil
	}
	if err := m.makeState(p.ID); err != nil {
		return nil, fmt.Errorf("каталог сессий пула: %w", err)
	}
	put := func(data []byte, exists bool) error {
		if !exists {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		return os.WriteFile(path, data, 0o644)
	}
	if err := put([]byte(next), true); err != nil {
		return nil, err
	}
	restore = func(ctx context.Context) {
		m.poolMu.Lock()
		defer m.poolMu.Unlock()
		if put(old, readErr == nil) == nil {
			_ = m.applyFPM(ctx, ver)
		}
	}
	if err := m.applyFPM(ctx, ver); err != nil {
		_ = put(old, readErr == nil)
		_ = m.applyFPM(ctx, ver)
		return nil, err
	}
	// сокет появляется не мгновенно: без него первые запросы получили бы 502
	if !m.Run.DryRun {
		for i := 0; i < 50; i++ {
			if _, err := os.Stat(m.PoolSocket(ver, p.ID)); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return restore, nil
}

// RemovePools удаляет пулы сайта во всех версиях, кроме keep.
func (m *Manager) RemovePools(ctx context.Context, id, keep string) error {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	files, _ := filepath.Glob(m.poolFile("*", id))
	for _, f := range files {
		ver := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(f))))
		if ver == keep || !VerRe.MatchString(ver) {
			continue
		}
		if err := os.Remove(f); err != nil {
			return err
		}
		if err := m.applyFPM(ctx, ver); err != nil {
			return err
		}
	}
	if keep == "" && !m.Run.DryRun && id != "" {
		_ = os.RemoveAll(m.stateDir(id))
	}
	return nil
}
