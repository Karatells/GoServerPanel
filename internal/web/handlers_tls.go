package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"time"

	"goserverpanel/internal/execx"
	"goserverpanel/internal/pki"
	"goserverpanel/internal/store"
)

func (a *App) certs() (certs []store.CertMeta) {
	a.Store.View(func(d *store.Data) { certs = append(certs, d.Certs...) })
	return
}

// clientCAUsers — домены, пускающие по сертификатам этого CA.
func (a *App) clientCAUsers(caID string) (out []string) {
	a.Store.View(func(d *store.Data) {
		for _, s := range d.Sites {
			if s.Options.ClientCA == caID {
				out = append(out, s.Domain)
			}
		}
	})
	return
}

// RefreshCRL переписывает списки отзыва, которыми пользуется nginx: у них ограниченный срок,
// а с просроченным CRL nginx отклоняет всех посетителей.
func (a *App) RefreshCRL(ctx context.Context, force bool) {
	cas := map[string]bool{}
	a.Store.View(func(d *store.Data) {
		for _, s := range d.Sites {
			if s.Options.ClientCA != "" {
				cas[s.Options.ClientCA] = true
			}
		}
	})
	changed := false
	for id := range cas {
		if !force && a.PKI.CRLAge(id) < 7*24*time.Hour {
			continue
		}
		if _, _, err := a.PKI.ClientCAFiles(id, a.certs()); err != nil {
			a.Run.Log("CRL %s: %v", id, err)
			continue
		}
		changed = true
	}
	if changed && a.Nginx.Installed() {
		if err := a.Nginx.Reload(ctx); err != nil {
			a.Run.Log("перезагрузка nginx после CRL: %v", err)
		}
	}
}

// MaintainCRL — фоновое обновление раз в 12 часов.
func (a *App) MaintainCRL(ctx context.Context) {
	for {
		a.RefreshCRL(ctx, false)
		select {
		case <-ctx.Done():
			return
		case <-time.After(12 * time.Hour):
		}
	}
}

func (a *App) addCert(w http.ResponseWriter, r *http.Request, meta store.CertMeta, action string) {
	if err := a.Store.Update(func(d *store.Data) error { d.Certs = append(d.Certs, meta); return nil }); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.audit(r, action, meta.Domain+" #"+meta.Serial)
	writeJSON(w, 201, meta)
}

func (a *App) handlePKIImportCert(w http.ResponseWriter, r *http.Request) {
	var in struct{ Cert, Key string }
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if !decode(w, r, &in) {
		return
	}
	meta, err := a.PKI.ImportCert(in.Cert, in.Key)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.addCert(w, r, meta, "pki.cert.import")
}

func (a *App) handlePKIClient(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CAID string `json:"ca_id"`
		Name string
		Days int
	}
	if !decode(w, r, &in) {
		return
	}
	meta, err := a.PKI.IssueClient(in.CAID, in.Name, in.Days)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.addCert(w, r, meta, "pki.client")
}

// handlePKIBundle отдаёт клиентский сертификат вместе с ключом (.p12 для браузера или PEM).
func (a *App) handlePKIBundle(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password, Format string }
	if !decode(w, r, &in) {
		return
	}
	meta, ok := a.certMeta(r.PathValue("serial"))
	if !ok || meta.Kind != pki.KindClient || meta.Revoked {
		fail(w, 404, "клиентский сертификат не найден или отозван")
		return
	}
	cert, key, ok := a.PKI.Paths(meta.Serial)
	if !ok {
		fail(w, 404, "файлы сертификата не найдены")
		return
	}
	var data []byte
	if in.Format == "pem" {
		c, err1 := os.ReadFile(cert)
		k, err2 := os.ReadFile(key)
		if err1 != nil || err2 != nil {
			fail(w, 500, "не удалось прочитать файлы")
			return
		}
		data = append(c, k...)
	} else {
		if len(in.Password) < 4 || strings.ContainsAny(in.Password, "\r\n") {
			fail(w, 400, "пароль файла: не меньше 4 символов")
			return
		}
		var out bytes.Buffer
		if _, err := a.Run.Do(r.Context(), execx.Opts{Stdin: strings.NewReader(in.Password + "\n"), Stdout: &out},
			"openssl", "pkcs12", "-export", "-inkey", key, "-in", cert, "-name", meta.Domain, "-passout", "stdin"); err != nil {
			fail(w, 500, "openssl: "+err.Error())
			return
		}
		data = out.Bytes()
	}
	a.audit(r, "pki.client.download", meta.Domain+" #"+meta.Serial)
	writeJSON(w, 200, map[string]any{"data": base64.StdEncoding.EncodeToString(data)})
}

// handleElevate подтверждает пароль: после этого 5 минут разрешены опасные действия.
func (a *App) handleElevate(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password, TOTP string }
	if !decode(w, r, &in) {
		return
	}
	if a.elevate(w, r, in.Password, in.TOTP) {
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}

// guardDangerous требует пароль, если правка добавляет директивы, дающие выполнение кода или чтение чужих файлов.
func (a *App) guardDangerous(w http.ResponseWriter, r *http.Request, old, next string) bool {
	found := a.Nginx.Dangerous(old, next)
	if len(found) == 0 || a.elevated5(r) {
		return true
	}
	writeJSON(w, 403, map[string]any{"error": "опасные директивы требуют подтверждения паролем: " + strings.Join(found, "; "), "need_elevate": true, "need_totp": a.userFrom(r).TOTPEnabled})
	return false
}

// customText — всё, что пользователь пишет в конфиг сайта своими словами.
func customText(s store.Site) string {
	parts := []string{s.Extra, s.RawConfig}
	for _, l := range s.Options.Locations {
		parts = append(parts, l.Extra)
	}
	return strings.Join(parts, "\n")
}
