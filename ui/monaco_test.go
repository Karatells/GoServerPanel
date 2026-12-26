package ui

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

// Страница обращается к файлам редактора по именам, которые меняются с версией.
func TestMonacoNames(t *testing.T) {
	js, err := content.ReadFile("static/ide.js")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`'(\w+\.worker-[\w-]+)'`).FindAllSubmatch(js, -1)
	if len(found) != 5 {
		t.Fatal(len(found))
	}
	for _, m := range found {
		if monaco()["vs/assets/"+string(m[1])+".js"] == nil {
			t.Errorf("нет %s", m[1])
		}
	}
}

func TestMonaco(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /monaco/{ver}/{path...}", Monaco)
	get := func(p, enc string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", p, nil)
		r.Header.Set("Accept-Encoding", enc)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	plain := get("/monaco/x/vs/loader.js", "").Body.String()
	z, err := gzip.NewReader(get("/monaco/x/vs/loader.js", "gzip").Body)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z) // проверяет и контрольную сумму
	if err != nil || len(b) < 1000 || string(b) != plain {
		t.Fatal(err, len(b), len(plain))
	}
	if get("/monaco/x/vs/nope.js", "").Code != 404 {
		t.Fatal("404")
	}
}
