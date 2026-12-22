// Package php: обнаружение версий PHP-FPM, модули и php.ini (через apt/phpenmod).
package php

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"goserverpanel/internal/config"
	"goserverpanel/internal/execx"
)

var Supported = []string{"7.4", "8.1", "8.2", "8.3", "8.4"}

var (
	VerRe    = regexp.MustCompile(`^\d\.\d$`)
	ModRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	iniValRe = regexp.MustCompile(`^[A-Za-z0-9_./:+\- ]{1,64}$`)
)

// Разрешённые директивы php.ini для редактирования из интерфейса.
var IniKeys = []string{"memory_limit", "upload_max_filesize", "post_max_size", "max_execution_time", "max_input_vars", "display_errors", "date.timezone", "opcache.enable"}

type Version struct {
	Version   string `json:"version"`
	Installed bool   `json:"installed"`
	Socket    string `json:"socket"`
	Service   string `json:"service"`
}

// Module — пакет php<ver>-<name>. Один пакет может нести несколько расширений
// (mysql → mysqli, mysqlnd, pdo_mysql), поэтому состояние считается по расширениям.
type Module struct {
	Name       string   `json:"name"`
	Installed  bool     `json:"installed"`
	Enabled    bool     `json:"enabled"` // все расширения включены для PHP-FPM
	Loaded     bool     `json:"loaded"`  // PHP-FPM действительно их загружает
	Extensions []string `json:"extensions"`
	Version    string   `json:"version,omitempty"`
	Candidate  string   `json:"candidate,omitempty"`
	Upgradable bool     `json:"upgradable"`
	Required   bool     `json:"required"` // от пакета зависит сам PHP-FPM — удалять нельзя
}

type Manager struct {
	Cfg *config.Config
	Run *execx.Runner
	// настраиваются в тестах; пустой SbinDir — не проверять наличие бинарника php-fpm
	InfoDir string // списки файлов пакетов dpkg
	SbinDir string

	StateDir string     // сессии и временные файлы отдельных пулов
	poolMu   sync.Mutex // очередь изменений pool.d
}

// служебные пакеты, не являющиеся модулями FPM
var notModules = map[string]bool{"fpm": true, "cli": true, "common": true, "dev": true, "dbg": true, "cgi": true, "phpdbg": true, "embed": true, "litespeed": true, "apcu-bc": true}

var common = []string{"curl", "gd", "imagick", "redis", "opcache", "mbstring", "xml", "zip", "mysql", "pgsql", "intl", "bcmath", "sqlite3", "soap", "memcached", "xdebug"}

func (m *Manager) infoDir() string {
	if m.InfoDir != "" {
		return m.InfoDir
	}
	return "/var/lib/dpkg/info"
}

// extensions — расширения пакета по списку его файлов. Основные пакеты кладут ini в
// /usr/share/php<ver>-<name>/, пакеты PECL (apcu, redis, imagick…) — сразу в mods-available.
func (m *Manager) extensions(ver, name string) []string {
	pkg := "php" + ver + "-" + name
	set := map[string]bool{}
	for _, list := range []string{pkg + ".list", pkg + ":*.list"} {
		files, _ := filepath.Glob(filepath.Join(m.infoDir(), list))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			for _, l := range strings.Split(string(b), "\n") {
				if strings.HasSuffix(l, ".ini") && (strings.HasPrefix(l, "/usr/share/"+pkg+"/") || strings.HasPrefix(l, "/etc/php/"+ver+"/mods-available/")) {
					set[strings.TrimSuffix(filepath.Base(l), ".ini")] = true
				}
			}
		}
	}
	out := []string{}
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// enabledExts — расширения, включённые для FPM (ссылки conf.d/NN-имя.ini).
func (m *Manager) enabledExts(ver string) map[string]bool {
	res := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(m.Cfg.PHPEtcDir, ver, "fpm", "conf.d", "*.ini"))
	for _, f := range files {
		if pr, name, ok := strings.Cut(strings.TrimSuffix(filepath.Base(f), ".ini"), "-"); ok && pr != "" && pr != "99" {
			res[name] = true
		}
	}
	return res
}

// loadedExts — то, что реально загружает php-fpm (не консольный php: у него свои настройки).
func (m *Manager) loadedExts(ctx context.Context, ver string) map[string]bool {
	res := map[string]bool{}
	out, err := m.Run.Query(ctx, "php-fpm"+ver, "-m")
	if err != nil {
		return res
	}
	for _, l := range strings.Split(out, "\n") {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" || strings.HasPrefix(l, "[") || strings.Contains(l, " warning") {
			continue
		}
		if l == "zend opcache" {
			l = "opcache"
		}
		res[l] = true
	}
	return res
}

type pkgState struct{ installed, candidate string }

// parsePolicy разбирает вывод `apt-cache policy`; виртуальные пакеты не имеют кандидата.
func parsePolicy(out string) map[string]pkgState {
	res := map[string]pkgState{}
	cur := ""
	for _, l := range strings.Split(out, "\n") {
		if l != "" && l[0] != ' ' {
			cur = strings.TrimSuffix(strings.TrimSpace(l), ":")
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(l), ": ")
		if !ok || cur == "" || (k != "Installed" && k != "Candidate") {
			continue
		}
		if v == "(none)" {
			v = ""
		}
		st := res[cur]
		if k == "Installed" {
			st.installed = v
		} else {
			st.candidate = v
		}
		res[cur] = st
	}
	return res
}

// required — пакеты, от которых зависят fpm/cli/common этой версии.
func (m *Manager) required(ctx context.Context, ver string) map[string]bool {
	res := map[string]bool{}
	p := "php" + ver + "-"
	out, err := m.Run.Query(ctx, "apt-cache", "depends", p+"fpm", p+"cli", p+"common")
	if err != nil {
		return res
	}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "Depends:" && strings.HasPrefix(f[1], p) {
			res[strings.TrimPrefix(f[1], p)] = true
		}
	}
	return res
}

func (m *Manager) Socket(ver string) string {
	return filepath.Join(m.Cfg.PHPSocketDir, "php"+ver+"-fpm.sock")
}

func (m *Manager) Versions() []Version {
	have := map[string]bool{}
	dirs, _ := filepath.Glob(filepath.Join(m.Cfg.PHPEtcDir, "*", "fpm"))
	for _, d := range dirs {
		v := filepath.Base(filepath.Dir(d))
		if m.SbinDir != "" { // каталог настроек остаётся и после удаления пакета
			if _, err := os.Stat(filepath.Join(m.SbinDir, "php-fpm"+v)); err != nil {
				continue
			}
		}
		have[v] = true
	}
	set := map[string]bool{}
	for _, v := range Supported {
		set[v] = true
	}
	for v := range have {
		set[v] = true
	}
	var list []string
	for v := range set {
		if VerRe.MatchString(v) {
			list = append(list, v)
		}
	}
	sort.Strings(list)
	out := []Version{}
	for _, v := range list {
		out = append(out, Version{Version: v, Installed: have[v], Socket: m.Socket(v), Service: "php" + v + "-fpm"})
	}
	return out
}

func (m *Manager) Installed(ver string) bool {
	for _, v := range m.Versions() {
		if v.Version == ver {
			return v.Installed
		}
	}
	return false
}

// Install устанавливает php-fpm выбранной версии (вывод — в w).
func (m *Manager) Install(ctx context.Context, w io.Writer, ver string) error {
	if !VerRe.MatchString(ver) {
		return fmt.Errorf("некорректная версия")
	}
	o := execx.Opts{Stdout: w}
	if !m.Run.DryRun && execx.Exists("add-apt-repository") {
		if _, err := os.Stat("/etc/apt/sources.list.d"); err == nil {
			ents, _ := filepath.Glob("/etc/apt/sources.list.d/*ondrej*")
			if len(ents) == 0 {
				fmt.Fprintln(w, "→ Подключаю репозиторий ondrej/php")
				if _, err := m.Run.Do(ctx, o, "add-apt-repository", "-y", "ppa:ondrej/php"); err != nil {
					fmt.Fprintln(w, "  (не удалось подключить репозиторий, продолжаю со штатным)")
				}
			}
		}
	}
	fmt.Fprintln(w, "→ apt-get update")
	if _, err := m.Run.Do(ctx, o, "apt-get", "update"); err != nil {
		return err
	}
	pk := []string{"install", "-y", "php" + ver + "-fpm", "php" + ver + "-cli", "php" + ver + "-common"}
	fmt.Fprintln(w, "→ apt-get", strings.Join(pk, " "))
	_, err := m.Run.Do(ctx, o, "apt-get", pk...)
	return err
}

func (m *Manager) Modules(ctx context.Context, ver string) ([]Module, error) {
	if !VerRe.MatchString(ver) {
		return nil, fmt.Errorf("некорректная версия")
	}
	prefix := "php" + ver + "-"
	names := map[string]bool{}
	for _, k := range common {
		names[k] = true
	}
	if out, err := m.Run.Query(ctx, "apt-cache", "pkgnames", prefix); err == nil {
		for _, l := range strings.Split(out, "\n") {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, prefix) {
				names[strings.TrimPrefix(l, prefix)] = true
			}
		}
	}
	var list []string
	for k := range names {
		if ModRe.MatchString(k) && !notModules[k] {
			list = append(list, k)
		}
	}
	sort.Strings(list)
	args := []string{"policy"}
	for _, k := range list {
		args = append(args, prefix+k)
	}
	policy := map[string]pkgState{}
	if out, err := m.Run.Query(ctx, "apt-cache", args...); err == nil {
		policy = parsePolicy(out)
	}
	enabled, loaded, required := m.enabledExts(ver), m.loadedExts(ctx, ver), m.required(ctx, ver)
	out := make([]Module, 0, len(list))
	for _, k := range list {
		st := policy[prefix+k]
		if st.installed == "" && st.candidate == "" {
			continue // виртуальный или отсутствующий пакет: поставить его нельзя
		}
		mod := Module{Name: k, Installed: st.installed != "", Version: st.installed, Candidate: st.candidate, Required: required[k], Extensions: []string{}}
		if mod.Installed {
			mod.Upgradable = st.candidate != "" && st.candidate != st.installed
			mod.Extensions = m.extensions(ver, k)
			mod.Enabled, mod.Loaded = len(mod.Extensions) > 0, len(mod.Extensions) > 0
			for _, e := range mod.Extensions {
				mod.Enabled = mod.Enabled && enabled[e]
				mod.Loaded = mod.Loaded && loaded[strings.ToLower(e)]
			}
		}
		out = append(out, mod)
	}
	return out, nil
}

// ModuleAction: install | remove (apt) и enable | disable (phpenmod/phpdismod).
// После изменения проверяется, что PHP-FPM действительно пришёл в нужное состояние.
func (m *Manager) ModuleAction(ctx context.Context, w io.Writer, ver, name, action string) error {
	if !VerRe.MatchString(ver) || !ModRe.MatchString(name) || notModules[name] {
		return fmt.Errorf("некорректные параметры")
	}
	o := execx.Opts{Stdout: w}
	pkg := "php" + ver + "-" + name
	toggle := func(cmd string) error {
		exts := m.extensions(ver, name)
		if len(exts) == 0 {
			if m.Run.DryRun {
				exts = []string{name}
			} else {
				return fmt.Errorf("пакет %s не установлен или не содержит расширений", pkg)
			}
		}
		fmt.Fprintf(w, "→ %s %s\n", cmd, strings.Join(exts, " "))
		_, err := m.Run.Do(ctx, o, cmd, append([]string{"-v", ver, "-s", "fpm"}, exts...)...)
		return err
	}
	switch action {
	case "install":
		fmt.Fprintln(w, "→ apt-get update")
		if _, err := m.Run.Do(ctx, o, "apt-get", "update"); err != nil {
			return err
		}
		if !m.Run.DryRun {
			removed, err := m.wouldRemove(ctx, "install", pkg)
			if err != nil {
				return err
			}
			if len(removed) > 0 {
				return fmt.Errorf("%s конфликтует с установленными пакетами: %s — сначала удалите их", pkg, strings.Join(removed, ", "))
			}
		}
		if _, err := m.Run.Do(ctx, o, "apt-get", "install", "-y", pkg); err != nil {
			return err
		}
		// apt не включает заново расширение, выключенное до удаления
		if !m.Run.DryRun && len(m.extensions(ver, name)) > 0 {
			if err := toggle("phpenmod"); err != nil {
				return err
			}
		}
	case "remove":
		if !m.Run.DryRun {
			removed, err := m.wouldRemove(ctx, "remove", pkg)
			if err != nil {
				return err
			}
			for _, p := range removed {
				switch p {
				case "php" + ver + "-fpm", "php" + ver + "-cli", "php" + ver + "-common":
					return fmt.Errorf("удаление %s удалит и %s — модуль обязателен для PHP, его можно только выключить", pkg, p)
				}
			}
			if len(removed) > 1 {
				fmt.Fprintf(w, "Вместе с модулем будут удалены зависящие от него пакеты: %s\n", strings.Join(removed, ", "))
			}
		}
		if _, err := m.Run.Do(ctx, o, "apt-get", "remove", "-y", pkg); err != nil {
			return err
		}
	case "enable":
		if err := toggle("phpenmod"); err != nil {
			return err
		}
	case "disable":
		if err := toggle("phpdismod"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("неизвестное действие %q", action)
	}
	if err := m.restart(ctx, w, ver); err != nil {
		return err
	}
	if m.Run.DryRun || action == "remove" {
		return nil
	}
	return m.verify(ctx, w, ver, name, action != "disable")
}

// wouldRemove — какие пакеты удалит apt, если выполнить действие (пробный прогон).
func (m *Manager) wouldRemove(ctx context.Context, action, pkg string) ([]string, error) {
	sim, err := m.Run.Query(ctx, "apt-get", "-s", action, pkg)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(sim, "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "Remv" {
			out = append(out, f[1])
		}
	}
	return out, nil
}

func (m *Manager) verify(ctx context.Context, w io.Writer, ver, name string, want bool) error {
	exts := m.extensions(ver, name)
	loaded := m.loadedExts(ctx, ver)
	var wrong []string
	for _, e := range exts {
		if loaded[strings.ToLower(e)] != want {
			wrong = append(wrong, e)
		}
	}
	if len(wrong) > 0 {
		if want {
			return fmt.Errorf("PHP-FPM не загрузил: %s (подробности: journalctl -u php%s-fpm)", strings.Join(wrong, ", "), ver)
		}
		return fmt.Errorf("расширения остались загруженными: %s", strings.Join(wrong, ", "))
	}
	state := "загружены в PHP-FPM"
	if !want {
		state = "выключены в PHP-FPM"
	}
	fmt.Fprintf(w, "✓ Расширения %s: %s\n", state, strings.Join(exts, ", "))
	return nil
}

// Upgrade обновляет все установленные пакеты этой версии PHP.
func (m *Manager) Upgrade(ctx context.Context, w io.Writer, ver string) error {
	if !VerRe.MatchString(ver) {
		return fmt.Errorf("некорректная версия")
	}
	o := execx.Opts{Stdout: w}
	fmt.Fprintln(w, "→ apt-get update")
	if _, err := m.Run.Do(ctx, o, "apt-get", "update"); err != nil {
		return err
	}
	out, err := m.Run.Query(ctx, "dpkg-query", "-W", "-f=${Package} ${db:Status-Abbrev}\n", "php"+ver+"-*")
	if err != nil {
		return err
	}
	args := []string{"install", "--only-upgrade", "-y"}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == "ii" {
			args = append(args, f[0])
		}
	}
	if len(args) == 3 {
		return fmt.Errorf("PHP %s не установлен", ver)
	}
	if _, err := m.Run.Do(ctx, o, "apt-get", args...); err != nil {
		return err
	}
	return m.restart(ctx, w, ver)
}

func (m *Manager) restart(ctx context.Context, w io.Writer, ver string) error {
	_, err := m.Run.Do(ctx, execx.Opts{Stdout: w}, "systemctl", "restart", "php"+ver+"-fpm")
	return err
}

func (m *Manager) iniPath(ver string) string {
	return filepath.Join(m.Cfg.PHPEtcDir, ver, "fpm", "conf.d", "99-goserverpanel.ini")
}

func (m *Manager) ReadIni(ver string) (map[string]string, error) {
	if !VerRe.MatchString(ver) {
		return nil, fmt.Errorf("некорректная версия")
	}
	res := map[string]string{}
	f, err := os.Open(m.iniPath(ver))
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && !strings.HasPrefix(strings.TrimSpace(k), ";") {
			res[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return res, nil
}

// WriteIni сохраняет только разрешённые директивы и перезапускает пул PHP-FPM.
func (m *Manager) WriteIni(ctx context.Context, ver string, vals map[string]string) error {
	if !VerRe.MatchString(ver) {
		return fmt.Errorf("некорректная версия")
	}
	allowed := map[string]bool{}
	for _, k := range IniKeys {
		allowed[k] = true
	}
	var keys []string
	for k, v := range vals {
		if !allowed[k] {
			return fmt.Errorf("директива %q не разрешена", k)
		}
		if !iniValRe.MatchString(v) {
			return fmt.Errorf("недопустимое значение для %s", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("; Managed by GoServerPanel\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s = %s\n", k, vals[k])
	}
	p := m.iniPath(ver)
	if st, err := os.Stat(filepath.Join(m.Cfg.PHPEtcDir, ver, "fpm")); err != nil || !st.IsDir() {
		return fmt.Errorf("PHP %s не установлен", ver)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return m.restart(ctx, io.Discard, ver)
}
