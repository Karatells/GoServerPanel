package store

import (
	"path/filepath"
	"testing"
)

// Второй процесс (`-reset-password`) меняет файл: работающая служба не должна его затирать.
func TestExternalChangeSurvives(t *testing.T) {
	p := filepath.Join(t.TempDir(), "panel.json")
	server, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Update(func(d *Data) error { d.Users = []User{{ID: "1", PassHash: "old"}}; return nil })
	cli, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Update(func(d *Data) error { d.Users[0].PassHash = "new"; return nil }); err != nil {
		t.Fatal(err)
	}
	var got string
	server.View(func(d *Data) { got = d.Users[0].PassHash })
	if got != "new" {
		t.Fatalf("View: %q", got)
	}
	_ = server.Update(func(d *Data) error { d.Audit = append(d.Audit, Audit{}); return nil })
	again, _ := Open(p)
	again.View(func(d *Data) { got = d.Users[0].PassHash })
	if got != "new" {
		t.Fatalf("after server write: %q", got)
	}
}

// Общие объекты nginx должны переживать перезапуск панели.
func TestNginxGlobalPersists(t *testing.T) {
	p := filepath.Join(t.TempDir(), "panel.json")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(d *Data) error {
		d.Nginx.Upstreams = []Upstream{{Name: "app", Servers: []string{"127.0.0.1:3000"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	again.View(func(d *Data) {
		if len(d.Nginx.Upstreams) != 1 || d.Nginx.Upstreams[0].Name != "app" {
			t.Errorf("потеряны объекты nginx: %+v", d.Nginx)
		}
	})
}
