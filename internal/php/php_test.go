package php

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"goserverpanel/internal/config"
)

func TestPackageState(t *testing.T) {
	d := t.TempDir()
	m := &Manager{Cfg: &config.Config{PHPEtcDir: filepath.Join(d, "etc")}, InfoDir: filepath.Join(d, "info")}
	files := map[string]string{
		"info/php8.1-mysql.list":                  "/usr/share/php8.1-mysql/mysql/mysqli.ini\n/usr/share/php8.1-mysql/mysql/pdo_mysql.ini\n/usr/share/doc/x.ini\n",
		"info/php8.1-apcu.list":                   "/etc/php/8.1/mods-available/apcu.ini\n/usr/lib/php/20210902/apcu.so\n",
		"etc/8.1/fpm/conf.d/20-mysqli.ini":        "",
		"etc/8.1/fpm/conf.d/99-goserverpanel.ini": "",
	}
	for f, body := range files {
		p := filepath.Join(d, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := m.extensions("8.1", "apcu"); !reflect.DeepEqual(got, []string{"apcu"}) {
		t.Fatalf("pecl extensions: %v", got)
	}
	if got := m.extensions("8.1", "mysql"); !reflect.DeepEqual(got, []string{"mysqli", "pdo_mysql"}) {
		t.Fatalf("extensions: %v", got)
	}
	if got := m.enabledExts("8.1"); !reflect.DeepEqual(got, map[string]bool{"mysqli": true}) {
		t.Fatalf("enabled: %v", got)
	}
}

func TestParsePolicy(t *testing.T) {
	got := parsePolicy("php8.1-zip:\n  Installed: 1.0\n  Candidate: 1.1\n  Version table:\n *** 1.0 500\nphp8.1-json:\n  Installed: (none)\n  Candidate: (none)\n")
	if got["php8.1-zip"] != (pkgState{"1.0", "1.1"}) || got["php8.1-json"] != (pkgState{}) {
		t.Fatalf("%+v", got)
	}
}
