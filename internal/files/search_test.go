package files

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSearch(t *testing.T) {
	b := newBox(t)
	b.put("a/index.php", "один\nдва Нужное\n")
	b.put("a/win.txt", "\xed\xf3\xe6\xed\xee\xe5")
	b.put("a/bin.dat", "\x00нужное")
	b.put(".env", "KEY=нужное")
	b.put("out.txt", "нужное")
	_ = os.Symlink("/etc", b.p("a/etc"))
	find := func(dir string, q Query) (out []string) {
		if _, err := b.m.Search(context.Background(), b.p(dir), q, func(f Found) error {
			rel, _ := filepath.Rel(b.root, f.Path)
			out = append(out, rel)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		dir  string
		q    Query
		want string
	}{
		{"", Query{Name: "*.PHP"}, "a/index.php"},
		{"", Query{Name: "ind"}, "a/index.php"},
		{"", Query{Text: "нужное"}, ".env a/index.php a/win.txt out.txt"},
		{"", Query{Text: "нужное", Case: true}, ".env a/win.txt out.txt"},
		{"a", Query{Text: "^два .+е$", Regexp: true}, "a/index.php"},
		{"", Query{Name: "*.txt", Text: "нужное"}, "a/win.txt out.txt"},
		{"", Query{Name: "passwd"}, ""},
	} {
		if got := strings.Join(find(c.dir, c.q), " "); got != c.want {
			t.Errorf("%+v: %q", c.q, got)
		}
	}
	for _, q := range []Query{{}, {Text: "(", Regexp: true}, {Name: "[*"}} {
		if _, err := b.m.Search(context.Background(), b.root, q, nil); err == nil {
			t.Errorf("%+v", q)
		}
	}
	b.put("many.txt", strings.Repeat("x\n", 100))
	if n := len(find("", Query{Name: "many", Text: "x"})); n != maxFoundFile {
		t.Error(n)
	}
}

func TestThumb(t *testing.T) {
	b := newBox(t)
	img := image.NewNRGBA(image.Rect(0, 0, 1000, 500))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	enc := func() string { var w bytes.Buffer; _ = png.Encode(&w, img); return w.String() }
	p := b.put("a.png", enc())
	d, ct, err := b.m.Thumb(context.Background(), p)
	if err != nil || ct != "image/jpeg" {
		t.Fatal(ct, err)
	}
	c, _, _ := image.DecodeConfig(bytes.NewReader(d))
	if c.Width != 256 || c.Height != 128 {
		t.Fatal(c.Width, c.Height)
	}
	img.Set(0, 0, color.Transparent)
	if _, ct, _ = b.m.Thumb(context.Background(), b.put("t.png", enc())); ct != "image/png" {
		t.Fatal(ct)
	}
	// размер в заголовке огромный, данных нет: распаковывать нельзя
	raw := []byte(enc())
	copy(raw[16:], []byte{0, 1, 0, 0, 0, 1, 0, 0})
	for n, s := range map[string]string{"bomb.png": string(raw), "x.png": "не картинка"} {
		if _, _, err := b.m.Thumb(context.Background(), b.put(n, s)); err == nil {
			t.Error(n)
		}
	}
}

func TestExtraRoots(t *testing.T) {
	b := newBox(t)
	data := t.TempDir()
	extra := t.TempDir()
	forbidden := []string{data}
	for _, p := range []string{"/", "/etc", "/proc/1", "/dev", data, data + "/x", filepath.Dir(data), "relative", "/нет-такого"} {
		if _, err := CheckRoot(p, forbidden); err == nil {
			t.Error(p)
		}
	}
	link := filepath.Join(extra, "l")
	_ = os.Symlink(data, link)
	if _, err := CheckRoot(link, forbidden); err == nil {
		t.Error("ссылка на запрещённый каталог")
	}
	r, err := CheckRoot(extra, forbidden)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.m.List(extra); err == nil {
		t.Fatal("каталог ещё не разрешён")
	}
	base := b.m.Roots()
	b.m.SetRoots(append(base, r))
	if _, _, err := b.m.List(extra); err != nil {
		t.Fatal(err)
	}
	b.m.SetRoots(base)
	if _, _, err := b.m.List(extra); err == nil {
		t.Fatal("после удаления доступ должен закрыться")
	}
}
