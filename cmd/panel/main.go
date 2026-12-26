// GoServerPanel — легковесная панель управления веб-сервером.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"goserverpanel/internal/auth"
	"goserverpanel/internal/config"
	"goserverpanel/internal/dbx"
	"goserverpanel/internal/pki"
	"goserverpanel/internal/store"
	"goserverpanel/internal/update"
	"goserverpanel/internal/web"
	"goserverpanel/ui"
)

func main() {
	// Панель запускает саму себя, чтобы подключиться к PostgreSQL от имени его системного пользователя.
	if len(os.Args) > 1 && os.Args[1] == dbx.DialCommand {
		if err := dbx.DialHelper(os.Args[2:]); err != nil {
			fmt.Print(err)
			os.Exit(1)
		}
		return
	}
	// Явные права (0600/0700) на секреты заданы в коде; umask 022 нужен, чтобы каталоги сайтов
	// и CMS не создавались закрытыми для nginx/php-fpm, даже если служба запущена с UMask=0077.
	syscall.Umask(0o022)
	cfgPath := flag.String("config", "config.yaml", "путь к config.yaml")
	reset := flag.String("reset-password", "", "сбросить пароль пользователя (новый пароль будет выведен) и выйти")
	showVer := flag.Bool("version", false, "показать версию")
	flag.Parse()
	if *showVer {
		fmt.Println("goserverpanel", update.Current)
		return
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatalf("data_dir: %v", err)
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "panel.json"))
	if err != nil {
		log.Fatalf("store: %v", err)
	}

	if *reset != "" {
		pw := auth.RandomString(16)
		h, _ := auth.HashPassword(pw)
		err := st.Update(func(d *store.Data) error {
			for i := range d.Users {
				if strings.EqualFold(d.Users[i].Username, *reset) {
					d.Users[i].PassHash = h
					return nil
				}
			}
			return errors.New("пользователь не найден")
		})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Новый пароль для %s: %s\n", *reset, pw)
		return
	}

	bootstrapAdmin(cfg, st)

	certs := &panelCert{cfg: cfg}
	if _, err := certs.get(nil); err != nil {
		log.Fatalf("tls: %v", err)
	}

	app, err := web.New(&cfg, st, ui.FS())
	if err != nil {
		log.Fatalf("init: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app.Mon.Start(ctx)
	app.FixSitePerms() // чинит права каталогов сайтов, созданных старыми версиями
	app.Nginx.Resume() // неподтверждённое изменение nginx должно откатиться и после перезапуска
	go app.MaintainCRL(context.Background())
	go app.MaintainFiles(ctx)
	go app.DBX.Maintain(ctx)
	go app.MaintainDB(ctx)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get},
	}
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
		app.DBX.Close()
		app.CloseConns()
	}()
	if cfg.DryRun {
		log.Printf("ВНИМАНИЕ: режим dry_run — изменяющие команды не выполняются")
	}
	log.Printf("GoServerPanel %s: https://%s", update.Current, cfg.Listen)
	if err := srv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// panelCert отдаёт сертификат панели и раз в сутки проверяет, не пора ли перевыпустить самоподписанный.
type panelCert struct {
	cfg     config.Config
	mu      sync.Mutex
	cert    *tls.Certificate
	checked time.Time
}

func (p *panelCert) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cert != nil && time.Since(p.checked) < 24*time.Hour {
		return p.cert, nil
	}
	_, statErr := os.Stat(p.cfg.TLSCert)
	if statErr != nil || pki.SelfSignedExpiring(p.cfg.TLSCert) {
		if err := pki.SelfSigned(p.cfg.TLSCert, p.cfg.TLSKey, localHosts()); err != nil {
			return nil, err
		}
		log.Printf("создан самоподписанный сертификат панели: %s", p.cfg.TLSCert)
	}
	c, err := tls.LoadX509KeyPair(p.cfg.TLSCert, p.cfg.TLSKey)
	if err != nil {
		if p.cert != nil {
			return p.cert, nil
		}
		return nil, err
	}
	p.cert, p.checked = &c, time.Now()
	return p.cert, nil
}

func localHosts() []string {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if h, err := os.Hostname(); err == nil {
		hosts = append(hosts, h)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				hosts = append(hosts, ipn.IP.String())
			}
		}
	}
	return hosts
}

// bootstrapAdmin создаёт первого администратора со случайным паролем.
func bootstrapAdmin(cfg config.Config, st *store.Store) {
	var n int
	st.View(func(d *store.Data) { n = len(d.Users) })
	if n > 0 {
		return
	}
	pw := auth.RandomString(16)
	h, err := auth.HashPassword(pw)
	if err != nil {
		log.Fatal(err)
	}
	if err := st.Update(func(d *store.Data) error {
		d.Users = append(d.Users, store.User{ID: store.NewID(), Username: "admin", PassHash: h, Role: "admin", Created: time.Now()})
		return nil
	}); err != nil {
		log.Fatal(err)
	}
	f := filepath.Join(cfg.DataDir, "initial_admin_password")
	_ = os.WriteFile(f, []byte(pw+"\n"), 0o600)
	fmt.Printf("\n=====================================================\n Создан администратор:  admin\n Пароль:                %s\n (также сохранён в %s — удалите после входа)\n=====================================================\n\n", pw, f)
}
