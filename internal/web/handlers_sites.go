package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"goserverpanel/internal/execx"
	"goserverpanel/internal/nginx"
	"goserverpanel/internal/php"
	"goserverpanel/internal/store"
)

func (a *App) findSite(id string) (s store.Site, ok bool) {
	a.Store.View(func(d *store.Data) {
		for _, x := range d.Sites {
			if x.ID == id {
				s, ok = x, true
			}
		}
	})
	return
}

func (a *App) certMeta(serial string) (c store.CertMeta, ok bool) {
	a.Store.View(func(d *store.Data) {
		for _, x := range d.Certs {
			if x.Serial == serial {
				c, ok = x, true
			}
		}
	})
	return
}

func (a *App) siteTLS(s store.Site) *nginx.TLS {
	if s.CertID == "" {
		return nil
	}
	if m, ok := a.certMeta(s.CertID); !ok || m.Revoked {
		return nil
	}
	if cert, key, ok := a.PKI.Paths(s.CertID); ok {
		t := &nginx.TLS{Cert: cert, Key: key}
		if ca := s.Options.ClientCA; ca != "" {
			// при ошибке пути остаются пустыми и сайт отвечает 503
			if caPath, crl, err := a.PKI.ClientCAFiles(ca, a.certs()); err == nil {
				t.ClientCA, t.CRL = caPath, crl
			} else {
				a.Run.Log("вход по сертификату %s: %v", s.Domain, err)
			}
		}
		return t
	}
	return nil
}

// publicSite убирает хеши паролей из ответа.
func publicSite(s store.Site) store.Site {
	users := append([]store.AuthUser(nil), s.Options.AuthUsers...)
	for i := range users {
		users[i].Hash, users[i].Password = "", ""
	}
	s.Options.AuthUsers = users
	return s
}

// keepHashes: пустой пароль в форме означает «не менять». Хеш из запроса не принимается.
func keepHashes(s *store.Site, old store.Site) {
	prev := map[string]string{}
	for _, u := range old.Options.AuthUsers {
		prev[u.Name] = u.Hash
	}
	for i := range s.Options.AuthUsers {
		s.Options.AuthUsers[i].Hash = prev[s.Options.AuthUsers[i].Name]
	}
}

// undoSite возвращает сайт в прежнее состояние после отката неподтверждённого изменения.
func (a *App) undoSite(data []byte) {
	var old store.Site
	if json.Unmarshal(data, &old) != nil {
		return
	}
	_ = a.Store.Update(func(d *store.Data) error {
		for i := range d.Sites {
			if d.Sites[i].ID == old.ID {
				d.Sites[i] = old
			}
		}
		return nil
	})
	_ = a.Nginx.RestoreAuth(old)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	keep := ""
	if ownPool(old) {
		keep = old.PHPVersion
		if _, err := a.PHP.EnsurePool(ctx, old.PHPVersion, a.sitePool(old)); err != nil && a.Run.Log != nil {
			a.Run.Log("пул PHP после отката: %v", err)
		}
	}
	_ = a.PHP.RemovePools(ctx, old.ID, keep)
}

// siteNote подписывает изменение сайта; old — что вернуть, если его не подтвердят.
func (a *App) siteNote(r *http.Request, what string, old store.Site, confirm bool) context.Context {
	b, _ := json.Marshal(old)
	return nginx.WithUndo(a.nginxNote(r, what, confirm), b)
}

func (a *App) checkDefaultServer(s store.Site) error {
	if !s.Options.DefaultServer || !s.Enabled {
		return nil
	}
	var other string
	a.Store.View(func(d *store.Data) {
		for _, o := range d.Sites {
			if o.ID != s.ID && o.Enabled && o.Options.DefaultServer {
				other = o.Domain
			}
		}
	})
	if other != "" {
		return fmt.Errorf("сервером по умолчанию уже назначен %s", other)
	}
	return nil
}

func ownPool(s store.Site) bool {
	return s.Options.Pool.Enabled && s.PHPVersion != "" && s.Enabled
}

func (a *App) siteSock(s store.Site) string {
	switch {
	case s.PHPVersion == "":
		return ""
	case s.Options.Pool.Enabled:
		return a.PHP.PoolSocket(s.PHPVersion, s.ID)
	}
	return a.PHP.Socket(s.PHPVersion)
}

func (a *App) sitePool(s store.Site) php.Pool {
	// каталог сайта целиком (public_html и соседние), но не весь www_root
	base := filepath.Clean(s.Root)
	if parent := filepath.Dir(base); strings.HasPrefix(parent, filepath.Clean(a.Cfg.WWWRoot)+string(filepath.Separator)) {
		base = parent
	}
	p := s.Options.Pool
	return php.Pool{ID: s.ID, Domain: s.Domain, Base: []string{base}, MaxChildren: p.MaxChildren,
		MemoryLimit: p.MemoryLimit, MaxExecution: p.MaxExecution, UploadMax: p.UploadMax, DisplayErrors: p.DisplayErrors}
}

// applySite: сначала пул PHP (чтобы nginx не указывал на отсутствующий сокет), потом конфиг,
// и только после успеха убираются ненужные пулы.
func (a *App) applySite(ctx context.Context, s store.Site) (string, error) {
	restore := func(context.Context) {}
	if ownPool(s) {
		var err error
		if restore, err = a.PHP.EnsurePool(ctx, s.PHPVersion, a.sitePool(s)); err != nil {
			return "", err
		}
	}
	out, err := a.Nginx.Apply(ctx, s, a.siteTLS(s), a.siteSock(s))
	if err != nil {
		restore(ctx)
		return out, err
	}
	keep := ""
	if ownPool(s) {
		keep = s.PHPVersion
	}
	if err := a.PHP.RemovePools(ctx, s.ID, keep); err != nil {
		a.Run.Log("пул PHP сайта %s: %v", s.Domain, err)
	}
	return out, nil
}

// ensureTraversable добавляет r-x для group/other на каждом каталоге от root вверх до www_root,
// иначе nginx/php-fpm (www-data) не смогут дойти до файлов сайта (stat() ... Permission denied).
func (a *App) ensureTraversable(root string) {
	base := filepath.Clean(a.Cfg.WWWRoot)
	for d := filepath.Clean(root); d == base || strings.HasPrefix(d, base+string(filepath.Separator)); d = filepath.Dir(d) {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			if m := st.Mode().Perm(); m&0o055 != 0o055 {
				_ = os.Chmod(d, m|0o055)
			}
		}
		if d == base {
			break
		}
	}
}

// FixSitePerms исправляет права каталогов всех сайтов (вызывается при старте панели).
func (a *App) FixSitePerms() {
	a.Store.View(func(d *store.Data) {
		for _, s := range d.Sites {
			if s.Root != "" {
				a.ensureTraversable(s.Root)
			}
		}
	})
}

func (a *App) prepareRoot(root, phpVer string) error {
	if root == "" {
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	a.ensureTraversable(root)
	if ents, _ := os.ReadDir(root); len(ents) == 0 {
		page := "<!doctype html><meta charset=utf-8><title>Сайт готов</title><h1>Сайт создан в GoServerPanel</h1>\n"
		_ = os.WriteFile(filepath.Join(root, "index.html"), []byte(page), 0o644)
	}
	if !a.Cfg.DryRun && a.Cfg.WebUser != "" {
		_, _ = a.Run.Do(context.Background(), execx.Opts{}, "chown", "-R", a.Cfg.WebUser+":"+a.Cfg.WebUser, root)
	}
	return nil
}

func (a *App) checkSiteRefs(s *store.Site, selfID string) error {
	if s.PHPVersion != "" && !a.Cfg.DryRun && !a.PHP.Installed(s.PHPVersion) {
		return fmt.Errorf("PHP %s не установлен — установите его в разделе «PHP & Модули»", s.PHPVersion)
	}
	if s.CertID != "" {
		if m, ok := a.certMeta(s.CertID); !ok || m.Revoked || m.Kind != "" {
			return fmt.Errorf("сертификат не найден, отозван или не является серверным")
		}
	}
	if ca := s.Options.ClientCA; ca != "" {
		if _, _, err := a.PKI.ClientCAFiles(ca, a.certs()); err != nil {
			return fmt.Errorf("вход по сертификату: %w", err)
		}
	}
	var clash string
	a.Store.View(func(d *store.Data) {
		names := map[string]bool{s.Domain: true}
		for _, x := range s.Aliases {
			names[x] = true
		}
		for _, o := range d.Sites {
			if o.ID == selfID {
				continue
			}
			for _, n := range append([]string{o.Domain}, o.Aliases...) {
				if names[n] {
					clash = n
				}
			}
		}
	})
	if clash != "" {
		return fmt.Errorf("имя %q уже используется другим сайтом", clash)
	}
	return nil
}

// createSite — общая логика создания сайта (используется API и установщиком CMS).
func (a *App) createSite(ctx context.Context, s *store.Site) error {
	if s.Root == "" && len(s.Proxies) == 0 && s.RawConfig == "" {
		s.Root = filepath.Join(a.Cfg.WWWRoot, strings.ToLower(strings.TrimSpace(s.Domain)), "public_html")
	}
	if err := nginx.Validate(s, a.Cfg.WWWRoot); err != nil {
		return err
	}
	if err := a.checkSiteRefs(s, ""); err != nil {
		return err
	}
	keepHashes(s, store.Site{})
	s.ID, s.Created, s.Enabled = store.NewID(), time.Now(), true
	if err := a.checkDefaultServer(*s); err != nil {
		return err
	}
	if err := a.prepareRoot(s.Root, s.PHPVersion); err != nil {
		return err
	}
	if _, err := a.applySite(ctx, *s); err != nil {
		return err
	}
	return a.Store.Update(func(d *store.Data) error { d.Sites = append(d.Sites, *s); return nil })
}

func (a *App) handleSites(w http.ResponseWriter, r *http.Request) {
	var list []store.Site
	a.Store.View(func(d *store.Data) {
		for _, s := range d.Sites {
			list = append(list, publicSite(s))
		}
	})
	if list == nil {
		list = []store.Site{}
	}
	writeJSON(w, 200, list)
}

func (a *App) handleSiteGet(w http.ResponseWriter, r *http.Request) {
	s, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	writeJSON(w, 200, publicSite(s))
}

func (a *App) handleSiteCreate(w http.ResponseWriter, r *http.Request) {
	var s store.Site
	if !decode(w, r, &s) {
		return
	}
	if !a.guardDangerous(w, r, "", customText(s)) {
		return
	}
	if err := a.createSite(r.Context(), &s); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "site.create", s.Domain)
	writeJSON(w, 201, publicSite(s))
}

func (a *App) handleSiteUpdate(w http.ResponseWriter, r *http.Request) {
	old, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	var s store.Site
	if !decode(w, r, &s) {
		return
	}
	if s.Version != 0 && s.Version != old.Version && r.URL.Query().Get("check") != "1" {
		fail(w, 409, "сайт изменили, пока вы его редактировали: откройте настройки заново")
		return
	}
	s.ID, s.Created, s.CMS = old.ID, old.Created, old.CMS
	s.Version = old.Version + 1
	keepHashes(&s, old)
	if err := nginx.Validate(&s, a.Cfg.WWWRoot); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.checkSiteRefs(&s, s.ID); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.checkDefaultServer(s); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if r.URL.Query().Get("check") == "1" {
		a.checkSite(w, r, old, s)
		return
	}
	if !a.guardDangerous(w, r, customText(old), customText(s)) {
		return
	}
	if err := a.prepareRoot(s.Root, s.PHPVersion); err != nil {
		fail(w, 500, err.Error())
		return
	}
	// при переименовании старый файл удаляется следом, поэтому окна подтверждения нет
	if _, err := a.applySite(a.siteNote(r, "сайт "+s.Domain, old, old.Domain == s.Domain), s); err != nil {
		_ = a.Nginx.RestoreAuth(old)
		fail(w, 400, err.Error())
		return
	}
	if old.Domain != s.Domain {
		_ = a.Nginx.Remove(r.Context(), old.Domain)
	}
	_ = a.Store.Update(func(d *store.Data) error {
		for i := range d.Sites {
			if d.Sites[i].ID == s.ID {
				d.Sites[i] = s
			}
		}
		return nil
	})
	a.audit(r, "site.update", s.Domain)
	writeJSON(w, 200, map[string]any{"site": publicSite(s), "pending": a.Nginx.PendingChange() != nil})
}

func (a *App) handleSiteDelete(w http.ResponseWriter, r *http.Request) {
	s, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	if err := a.Nginx.Remove(a.nginxNote(r, "удалён сайт "+s.Domain, false), s.Domain); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.PHP.RemovePools(r.Context(), s.ID, ""); err != nil && a.Run.Log != nil {
		a.Run.Log("пул PHP сайта %s: %v", s.Domain, err)
	}
	_ = a.Store.Update(func(d *store.Data) error {
		for i := range d.Sites {
			if d.Sites[i].ID == s.ID {
				d.Sites = append(d.Sites[:i], d.Sites[i+1:]...)
				break
			}
		}
		return nil
	})
	warning := ""
	if r.URL.Query().Get("purge") == "1" && s.Root != "" {
		warning = a.purgeSite(s)
	}
	a.audit(r, "site.delete", s.Domain)
	writeJSON(w, 200, map[string]any{"ok": true, "warning": warning})
}

// purgeSite удаляет файлы уже удалённого сайта: только внутри www_root и только
// если каталог не пересекается с корнями других сайтов.
func (a *App) purgeSite(s store.Site) string {
	www := filepath.Clean(a.Cfg.WWWRoot)
	inside := func(dir, p string) bool { return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) }
	var others []string
	a.Store.View(func(d *store.Data) {
		for _, o := range d.Sites {
			if o.Root != "" {
				others = append(others, filepath.Clean(o.Root))
			}
		}
	})
	candidates := []string{filepath.Clean(s.Root)}
	if base := filepath.Join(www, s.Domain); inside(base, candidates[0]) {
		candidates = append([]string{base}, candidates...)
	}
next:
	for _, target := range candidates {
		if target == www || !inside(www, target) {
			continue
		}
		for _, o := range others {
			if inside(target, o) || inside(o, target) {
				continue next
			}
		}
		if err := os.RemoveAll(target); err != nil {
			return "не удалось удалить файлы: " + err.Error()
		}
		return ""
	}
	return "файлы оставлены: каталог используется другим сайтом или находится вне " + www
}

func (a *App) handleSiteConfigGet(w http.ResponseWriter, r *http.Request) {
	s, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	gen := a.Nginx.Render(s, a.siteTLS(s), a.siteSock(s))
	cfg := gen
	if s.RawConfig != "" {
		cfg = s.RawConfig
	}
	writeJSON(w, 200, map[string]any{"config": cfg, "generated": gen, "raw": s.RawConfig != ""})
}

// handleSiteConfigPut сохраняет ручной конфиг (пустой — вернуться к генерируемому). Применяется только после nginx -t.
func (a *App) handleSiteConfigPut(w http.ResponseWriter, r *http.Request) {
	s, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	var in struct{ Config string }
	if !decode(w, r, &in) {
		return
	}
	old := s
	s.RawConfig = strings.ReplaceAll(in.Config, "\r\n", "\n")
	s.Version++
	if r.URL.Query().Get("check") != "1" && !a.guardDangerous(w, r, customText(old), customText(s)) {
		return
	}
	if s.RawConfig != "" && s.Protected {
		fail(w, 400, "сайт защищён входом: ручной конфиг не поддерживает защиту — сначала отключите её")
		return
	}
	if s.RawConfig == "" && s.Root == "" && len(s.Proxies) == 0 {
		fail(w, 400, "у сайта нет ни корня, ни прокси — генерируемый конфиг был бы пустым")
		return
	}
	if r.URL.Query().Get("check") == "1" {
		if _, err := a.Nginx.Check(r.Context(), s, a.siteTLS(s), a.siteSock(s)); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if _, err := a.applySite(a.siteNote(r, "конфиг "+s.Domain, old, true), s); err != nil {
		fail(w, 400, err.Error())
		return
	}
	_ = a.Store.Update(func(d *store.Data) error {
		for i := range d.Sites {
			if d.Sites[i].ID == s.ID {
				d.Sites[i].RawConfig = s.RawConfig
				d.Sites[i].Version = s.Version
			}
		}
		return nil
	})
	a.audit(r, "site.config", s.Domain)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleSiteLogs(w http.ResponseWriter, r *http.Request) {
	s, ok := a.findSite(r.PathValue("id"))
	if !ok {
		fail(w, 404, "сайт не найден")
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	out, err := a.Nginx.TailLog(s.Domain, r.URL.Query().Get("kind"), n)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"log": out})
}

func (a *App) handleNginxStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"installed": a.Nginx.Installed()})
}

func (a *App) handleNginxInstall(w http.ResponseWriter, r *http.Request) {
	if a.Nginx.Installed() {
		fail(w, 400, "nginx уже установлен")
		return
	}
	j := a.Jobs.Start("Установка nginx", func(ctx context.Context, w io.Writer) error { return a.Nginx.Install(ctx, w) })
	a.audit(r, "nginx.install", "")
	a.jobResp(w, j.ID)
}

func (a *App) handleNginxTest(w http.ResponseWriter, r *http.Request) {
	out, err := a.Nginx.Test(r.Context())
	writeJSON(w, 200, map[string]any{"ok": err == nil, "output": out})
}

func (a *App) handleNginxReload(w http.ResponseWriter, r *http.Request) {
	if err := a.Nginx.ReloadChecked(r.Context()); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.audit(r, "nginx.reload", "")
	writeJSON(w, 200, map[string]any{"ok": true})
}

// checkSite проверяет настройки из формы, ничего не сохраняя, и показывает будущий конфиг.
func (a *App) checkSite(w http.ResponseWriter, r *http.Request, old, s store.Site) {
	next := s.RawConfig
	if next == "" {
		next = a.Nginx.Render(s, a.siteTLS(s), a.siteSock(s))
	}
	prev := old.RawConfig
	if prev == "" {
		prev = a.Nginx.Render(old, a.siteTLS(old), a.siteSock(old))
	}
	res := map[string]any{"ok": true, "config": next, "diff": nginx.Diff(prev, next)}
	if _, err := a.Nginx.Check(r.Context(), s, a.siteTLS(s), a.siteSock(s)); err != nil {
		res["ok"], res["error"] = false, err.Error()
	}
	writeJSON(w, 200, res)
}
