package web

import (
	"os"
	"path/filepath"
	"testing"

	"goserverpanel/internal/config"
	"goserverpanel/internal/store"
)

func TestAttemptLimit(t *testing.T) {
	a := &App{attempts: map[string]*attempt{}}
	n := 0
	for i := 0; i < 30; i++ {
		if a.attemptAllowed("ip") {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("allowed %d", n)
	}
}

func TestPurgeKeepsOtherSites(t *testing.T) {
	www := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "p.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Cfg: &config.Config{WWWRoot: www}, Store: st}
	own := filepath.Join(www, "a.com", "public_html")
	other := filepath.Join(www, "a.com", "blog")
	for _, d := range []string{own, other} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = st.Update(func(d *store.Data) error { d.Sites = []store.Site{{Domain: "b.com", Root: other}}; return nil })
	if w := a.purgeSite(store.Site{Domain: "a.com", Root: own}); w != "" {
		t.Fatal(w)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("other site removed")
	}
	if _, err := os.Stat(own); err == nil {
		t.Fatal("own root kept")
	}
	if w := a.purgeSite(store.Site{Domain: "c.com", Root: other}); w == "" {
		t.Fatal("shared root must be kept")
	}
}

func TestFirstMissing(t *testing.T) {
	d := t.TempDir()
	if got := firstMissing(d, filepath.Join(d, "app")); got != filepath.Join(d, "app") {
		t.Fatalf("%q", got)
	}
}
