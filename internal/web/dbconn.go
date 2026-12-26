package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"goserverpanel/internal/databases"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/store"
)

// Соединения редактора баз: местные серверы и удалённые, добавленные администратором.

type dbConn struct {
	id, name string
	dbx      *dbx.Manager
	db       *databases.Manager
	stop     context.CancelFunc
}

type connKey struct{}

func connOf(r *http.Request) *dbConn { c, _ := r.Context().Value(connKey{}).(*dbConn); return c }

func (a *App) dbx(r *http.Request) *dbx.Manager {
	if c := connOf(r); c != nil {
		return c.dbx
	}
	return a.DBX
}

func (a *App) dbm(r *http.Request) *databases.Manager {
	if c := connOf(r); c != nil {
		return c.db
	}
	return a.DB
}

// onConn: на месте СУБД в адресе может стоять номер удалённого сервера. Обработчик получает обычное имя СУБД и нужное соединение.
func (a *App) onConn(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, id := "c", r.PathValue("c")
		if id == "" {
			key, id = "engine", r.PathValue("engine")
		}
		if id == "" {
			key, id = "", r.URL.Query().Get("c")
		}
		if id == "" || id == dbx.MySQL || id == dbx.Postgres {
			h(w, r)
			return
		}
		if a.userFrom(r).Role != "admin" {
			fail(w, 403, "недостаточно прав")
			return
		}
		c, err := a.conn(id)
		if err != nil {
			fail(w, 404, err.Error())
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), connKey{}, c))
		if key != "" {
			r.SetPathValue(key, c.dbx.Remote.Engine)
		}
		h(w, r)
	}
}

func (a *App) conn(id string) (*dbConn, error) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if c := a.conns[id]; c != nil {
		return c, nil
	}
	var s store.DBServer
	a.Store.View(func(d *store.Data) {
		if i := slices.IndexFunc(d.DB.Servers, func(s store.DBServer) bool { return s.ID == id }); i >= 0 {
			s = d.DB.Servers[i]
		}
	})
	if s.ID == "" {
		return nil, errors.New("сервер баз не найден")
	}
	c, err := a.openConn(s)
	if err != nil {
		return nil, err
	}
	if a.conns == nil {
		a.conns = map[string]*dbConn{}
	}
	a.conns[id] = c
	return c, nil
}

func (a *App) openConn(s store.DBServer) (*dbConn, error) {
	pass, err := a.openSecret(s.Secret)
	if err != nil {
		return nil, err
	}
	rem := &dbx.Remote{Engine: s.Engine, Host: s.Host, Port: s.Port, User: s.User, Pass: pass, DB: s.DB, TLS: s.TLS, CA: s.CA, KeyDir: a.sshDir()}
	if s.SSHHost != "" {
		rem.SSH = &dbx.SSH{Host: s.SSHHost, Port: s.SSHPort, User: s.SSHUser}
	}
	if err := rem.Check(); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	c := &dbConn{id: s.ID, name: s.Name, stop: stop, dbx: &dbx.Manager{Remote: rem, PGUser: rem.User}, db: &databases.Manager{Run: a.Run, BackupDir: filepath.Join(a.Cfg.DataDir, "backups", "remote", s.ID), Remote: rem.Tool}}
	go c.dbx.Maintain(ctx)
	return c, nil
}

func (c *dbConn) close() { c.stop(); c.dbx.Close() }

func (a *App) dropConn(id string) {
	a.connMu.Lock()
	c := a.conns[id]
	delete(a.conns, id)
	a.connMu.Unlock()
	if c != nil {
		c.close()
	}
}

// CloseConns закрывает подключения к удалённым серверам.
func (a *App) CloseConns() {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	for _, c := range a.conns {
		c.close()
	}
	a.conns = nil
}

func (a *App) sshDir() string { return filepath.Join(a.Cfg.DataDir, "ssh") }

// ---------- пароли ----------

// aead: ключ лежит отдельно от состояния панели, поэтому копия одного state.json паролей не раскрывает.
func (a *App) aead() (cipher.AEAD, error) {
	p := filepath.Join(a.Cfg.DataDir, "db.key")
	key, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
		f, e := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if e != nil {
			return nil, e
		}
		_, err = f.Write(key)
		if e := f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("файл db.key испорчен")
	}
	return cipher.NewGCM(b)
}

func (a *App) sealSecret(s string) (string, error) {
	g, err := a.aead()
	if err != nil {
		return "", err
	}
	n := make([]byte, g.NonceSize())
	_, _ = rand.Read(n)
	return base64.StdEncoding.EncodeToString(g.Seal(n, n, []byte(s), nil)), nil
}

func (a *App) openSecret(s string) (string, error) {
	g, err := a.aead()
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err == nil && len(b) > g.NonceSize() {
		if b, err = g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil); err == nil {
			return string(b), nil
		}
	}
	return "", errors.New("пароль сервера не расшифрован: введите его заново")
}

// ---------- список серверов ----------

func (a *App) handleDBServers(w http.ResponseWriter, r *http.Request) {
	out := []store.DBServer{}
	a.Store.View(func(d *store.Data) { out = append(out, d.DB.Servers...) })
	for i := range out {
		out[i].Secret = ""
	}
	writeJSON(w, 200, out)
}

func (a *App) handleDBServerKey(w http.ResponseWriter, r *http.Request) {
	a.connMu.Lock()
	k, err := dbx.SSHKey(r.Context(), a.sshDir())
	a.connMu.Unlock()
	reply(w, map[string]any{"key": k}, err)
}

// handleDBServerSave добавляет или меняет сервер. Сначала панель подключается: нерабочие данные не сохраняются.
func (a *App) handleDBServerSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		store.DBServer
		Pass *string `json:"pass"` // пусто при правке — прежний
	}
	if !decode(w, r, &in) || a.needElevate(w, r, "Подключение к серверу баз: подтвердите паролем") {
		return
	}
	s := in.DBServer
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		s.Name = s.Host
	}
	if len([]rune(s.Name)) > 40 {
		fail(w, 400, "название длиннее 40 знаков")
		return
	}
	var old *store.DBServer
	a.Store.View(func(d *store.Data) {
		if i := slices.IndexFunc(d.DB.Servers, func(x store.DBServer) bool { return x.ID == s.ID }); s.ID != "" && i >= 0 {
			x := d.DB.Servers[i]
			old = &x
		}
	})
	if s.ID != "" && old == nil {
		fail(w, 404, "сервер баз не найден")
		return
	}
	s.Secret = ""
	if in.Pass == nil {
		if old == nil {
			fail(w, 400, "укажите пароль")
			return
		}
		if old.Host != s.Host || old.Port != s.Port || old.SSHHost != s.SSHHost || old.TLS == "verify" && s.TLS != "verify" || old.CA != s.CA { // иначе сохранённый пароль можно было бы отправить на чужой адрес
			fail(w, 400, "адрес или защита соединения изменились: введите пароль ещё раз")
			return
		}
		s.Secret = old.Secret
	} else {
		var err error
		if s.Secret, err = a.sealSecret(*in.Pass); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if old == nil {
		s.ID = "r" + store.NewID()
	} else {
		s.Engine = old.Engine
	}
	c, err := a.openConn(s)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.Port = c.dbx.Remote.Port
	if c.dbx.Remote.SSH != nil {
		s.SSHPort = c.dbx.Remote.SSH.Port
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	ver, err := c.dbx.Ping(ctx)
	c.close()
	if err != nil {
		fail(w, 400, "Подключиться не удалось. "+dbx.ErrText(err))
		return
	}
	err = a.Store.Update(func(d *store.Data) error {
		if i := slices.IndexFunc(d.DB.Servers, func(x store.DBServer) bool { return x.ID == s.ID }); i >= 0 {
			d.DB.Servers[i] = s
			return nil
		}
		if len(d.DB.Servers) >= 50 {
			return errors.New("серверов уже 50")
		}
		d.DB.Servers = append(d.DB.Servers, s)
		return nil
	})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.dropConn(s.ID)
	a.audit(r, "db.server.save", s.Name+" ("+s.Host+")")
	writeJSON(w, 200, map[string]any{"id": s.ID, "version": ver})
}

func (a *App) handleDBServerDelete(w http.ResponseWriter, r *http.Request) {
	if a.needElevate(w, r, "Отключение сервера баз: подтвердите паролем") {
		return
	}
	id, name := r.PathValue("id"), ""
	err := a.Store.Update(func(d *store.Data) error {
		i := slices.IndexFunc(d.DB.Servers, func(x store.DBServer) bool { return x.ID == id })
		if i < 0 {
			return errors.New("сервер баз не найден")
		}
		name = d.DB.Servers[i].Name
		d.DB.Servers = slices.Delete(slices.Clone(d.DB.Servers), i, i+1)
		return nil
	})
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	a.dropConn(id)
	a.audit(r, "db.server.delete", name)
	writeJSON(w, 200, map[string]any{"ok": true})
}
