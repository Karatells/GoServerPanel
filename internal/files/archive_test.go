package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func (b *box) extract(name string, op Op) error {
	b.t.Helper()
	op.Action, op.Paths, op.Dest = "extract", []string{b.p(name)}, b.root
	_, err := b.do(op)
	b.noTemp()
	return err
}

func tarOf(t *testing.T, hs ...tar.Header) string {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, h := range hs {
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
			h.Size = 4
		}
		h.Mode = 0o4777
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = w.Write([]byte("data"))
		}
	}
	w.Close()
	return buf.String()
}

func TestArchiveRoundTrip(t *testing.T) {
	need := map[string]string{"tar.bz2": "bzip2", "tar.xz": "xz", "tar.zst": "zstd", "7z": "bsdtar"}
	for f, ext := range archiveExt {
		t.Run(f, func(t *testing.T) {
			if p := need[f]; p != "" {
				if _, err := exec.LookPath(p); err != nil {
					t.Skip("нет " + p)
				}
			}
			b := newBox(t)
			b.put("site/index.php", strings.Repeat("привет ", 5000))
			b.put("site/папка/ю.txt", "ю")
			b.put("site/node_modules/x.js", "x")
			b.put("site/a.log", "x")
			_ = os.Symlink("index.php", b.p("site/link"))
			b.must(Op{Action: "archive", Paths: []string{b.p("site")}, Dest: b.root, Name: "арх", Format: f, Exclude: []string{"node_modules", "*.log"}})
			b.noTemp()
			list, partial, err := b.m.ListArchive(context.Background(), b.p("арх"+ext))
			if err != nil || partial || len(list) != 5 {
				t.Fatalf("список: %v %v %v", list, partial, err)
			}
			if err := b.extract("арх"+ext, Op{Name: "out"}); err != nil {
				t.Fatal(err)
			}
			b.want("out/site/index.php", strings.Repeat("привет ", 5000))
			b.want("out/site/папка/ю.txt", "ю")
			b.gone("out/site/node_modules")
			b.gone("out/site/a.log")
			if l, _ := os.Readlink(b.p("out/site/link")); l != "index.php" {
				t.Fatal("ссылка", l)
			}
			// единственный каталог с тем же именем не вкладывается дважды; занятое имя получает «(копия)»
			if err := b.extract("арх"+ext, Op{Name: "site"}); err != nil {
				t.Fatal(err)
			}
			b.want("site (копия)/папка/ю.txt", "ю")
			// выборочно, относительно открытого каталога
			if err := b.extract("арх"+ext, Op{Name: "one", Base: "site", Items: []string{"site/папка"}}); err != nil {
				t.Fatal(err)
			}
			b.want("one/папка/ю.txt", "ю")
			b.gone("one/index.php")
		})
	}
}

func TestExtractExisting(t *testing.T) {
	b := newBox(t)
	b.put("a.tar", tarOf(t, tar.Header{Name: "d/x"}, tar.Header{Name: "d/y"}))
	b.put("d/x", "старый")
	if err := b.extract("a.tar", Op{Exists: "merge_skip"}); err != nil {
		t.Fatal(err)
	}
	b.want("d/x", "старый")
	b.want("d/y", "data")
	if err := b.extract("a.tar", Op{Exists: "merge"}); err != nil {
		t.Fatal(err)
	}
	b.want("d/x", "data")
	st, _ := os.Stat(b.p("d/x"))
	if st.Mode() != 0o755 {
		t.Fatal("suid и запись для всех должны сниматься:", st.Mode())
	}
}

func TestEvilArchives(t *testing.T) {
	b := newBox(t)
	out := filepath.Join(filepath.Dir(b.root), "evil")
	link := func(n, to string) tar.Header { return tar.Header{Name: n, Linkname: to, Typeflag: tar.TypeSymlink} }
	b.put("e.tar", tarOf(t,
		tar.Header{Name: "../evil"}, tar.Header{Name: "/evil"}, tar.Header{Name: "a/../../evil"}, tar.Header{Name: ".gsp-trash/x"},
		link("abs", "/etc"), link("up", ".."), link("a/ok", "../good"), link("chain", "a/b/../../.."),
		link("through", "a"), tar.Header{Name: "through/evil"},
		tar.Header{Name: "hard", Linkname: "../../etc/passwd", Typeflag: tar.TypeLink},
		tar.Header{Name: "good"}, tar.Header{Name: "hard2", Linkname: "good", Typeflag: tar.TypeLink},
		tar.Header{Name: "dev", Typeflag: tar.TypeChar}))
	if err := b.extract("e.tar", Op{Name: "o"}); err == nil {
		t.Fatal("об отклонённых записях нужно сообщить")
	}
	b.want("o/good", "data")
	b.want("o/hard2", "data")
	b.want("o/through/evil", "data") // обычный каталог: ссылка с этим именем не создана
	for _, n := range []string{"o/abs", "o/up", "o/chain", "o/hard", "o/dev", "o/a/evil", "evil"} {
		b.gone(n)
	}
	if _, err := os.Lstat(out); err == nil {
		t.Fatal("запись за пределами")
	}
	if l, _ := os.Readlink(b.p("o/a/ok")); l != "../good" {
		t.Fatal("допустимая ссылка потеряна")
	}
}

func TestSafeLink(t *testing.T) {
	for _, c := range []struct {
		name, to string
		ok       bool
	}{{"a", "b", true}, {"a", "../b", false}, {"d/a", "../b", true}, {"d/a", "../../b", false}, {"d/a", "x/../../..", false}, {"a", "/x", false}, {"a", "", false}, {"a", "./b", true}} {
		if (safeLink(c.name, c.to) == nil) != c.ok {
			t.Errorf("%s → %s", c.name, c.to)
		}
	}
}

func TestBomb(t *testing.T) {
	b := newBox(t)
	var buf bytes.Buffer
	g := gzip.NewWriter(&buf)
	_, _ = g.Write(make([]byte, ratioFrom+1<<20))
	g.Close()
	b.put("dump.sql.gz", buf.String())
	if err := b.extract("dump.sql.gz", Op{}); err == nil || !strings.Contains(err.Error(), "бомб") {
		t.Fatal(err)
	}
	b.gone("dump.sql")
	if err := b.extract("dump.sql.gz", Op{Trust: true}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(b.p("dump.sql")); err != nil || st.Size() != ratioFrom+1<<20 {
		t.Fatal(err)
	}
}

func TestZipOddities(t *testing.T) {
	b := newBox(t)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "\x8f\xe0\xa8\xa2\xa5\xe2\\\xe4.txt", NonUTF8: true})
	_, _ = w.Write([]byte("ok"))
	z.Close()
	b.put("w.zip", buf.String())
	if err := b.extract("w.zip", Op{}); err != nil {
		t.Fatal(err)
	}
	b.want("Привет/ф.txt", "ok")

	b.put("cut.zip", buf.String()[:buf.Len()-30])
	b.put("text.zip", "это не архив")
	b.put("cut.tgz", "\x1f\x8b\x08\x00мусор")
	for _, n := range []string{"cut.zip", "text.zip", "cut.tgz"} {
		if err := b.extract(n, Op{}); err == nil {
			t.Error(n)
		}
	}
	enc := []byte(buf.String())
	i := bytes.LastIndex(enc, []byte("PK\x01\x02"))
	enc[i+8] |= 1
	b.put("enc.zip", string(enc))
	if err := b.extract("enc.zip", Op{}); err == nil || !strings.Contains(err.Error(), "паролем") {
		t.Fatal(err)
	}
}

// Проверка на готовых архивах 7z и RAR: каталог задаётся переменной, в репозитории их нет.
func TestForeignSamples(t *testing.T) {
	dir := os.Getenv("ARCHIVE_SAMPLES")
	if dir == "" {
		t.Skip("ARCHIVE_SAMPLES не задан")
	}
	b := newBox(t)
	for n, ok := range map[string]bool{"r3.rar": true, "r5.rar": true, "z.7z": true, "enc.7z": false, "enc2.7z": false} {
		d, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		b.put(n, string(d))
		err = b.extract(n, Op{Name: n + ".d"})
		if (err == nil) != ok || (!ok && !strings.Contains(err.Error(), "паролем")) {
			t.Error(n, err)
		}
	}
}

func FuzzInnerName(f *testing.F) {
	for _, s := range []string{"a/b", "../x", "/x", "a//./b", "\xff/..", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		n, err := innerName(s)
		if err == nil && n != "" && !filepath.IsLocal(n) {
			t.Fatalf("%q → %q", s, n)
		}
	})
}
