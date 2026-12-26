package files

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // декодер для миниатюр
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------- поиск ----------

const (
	maxFound     = 1000
	maxFoundFile = 20 // строк из одного файла
	maxGrep      = 5 << 20
)

// Query — условия поиска. Пустое Name — любое имя.
type Query struct {
	Name   string // маска («*.php») или часть имени
	Text   string
	Regexp bool
	Case   bool
}

type Found struct {
	Path  string    `json:"path"`
	IsDir bool      `json:"is_dir"`
	Size  int64     `json:"size"`
	Mod   time.Time `json:"mod"`
	Line  int       `json:"line,omitempty"`
	Text  string    `json:"text,omitempty"`
}

// Search обходит каталог вниз и вызывает emit для каждой находки. partial — найдено больше предела.
// По ссылкам не ходит. Время ограничивает ctx.
func (m *Manager) Search(ctx context.Context, dir string, q Query, emit func(Found) error) (partial bool, err error) {
	name := strings.ToLower(strings.TrimSpace(q.Name))
	mask := strings.ContainsAny(name, "*?[")
	if _, err := path.Match(name, "x"); mask && err != nil {
		return false, errors.New("некорректная маска имени")
	}
	if name == "" && q.Text == "" {
		return false, errors.New("введите имя или текст")
	}
	var re *regexp.Regexp
	if q.Text != "" {
		s := q.Text
		if !q.Regexp {
			s = regexp.QuoteMeta(s)
		}
		if !q.Case {
			s = "(?i)" + s
		}
		if re, err = regexp.Compile(s); err != nil {
			return false, errors.New("некорректное выражение: " + err.Error())
		}
	}
	d, err := m.dest(dir)
	if err != nil {
		return false, err
	}
	defer d.Close()
	stop := errors.New("достаточно")
	n := 0
	send := func(f Found) error {
		if n++; n > maxFound {
			return stop
		}
		return emit(f)
	}
	var walk func(l loc) error
	walk = func(l loc) error {
		ns, err := l.names()
		if err != nil {
			return nil // недоступный каталог не прерывает поиск
		}
		for _, x := range ns {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := l.join(x)
			st, err := c.lstat()
			if err != nil {
				continue
			}
			low := strings.ToLower(x)
			ok := name == "" || (!mask && strings.Contains(low, name))
			if mask {
				ok, _ = path.Match(name, low)
			}
			f := Found{Path: c.abs(), IsDir: st.IsDir(), Size: st.Size(), Mod: st.ModTime()}
			if ok && re == nil {
				if err := send(f); err != nil {
					return err
				}
			}
			if ok && re != nil && st.Mode().IsRegular() && st.Size() <= maxGrep {
				if err := grep(c, re, func(line int, text string) error {
					f.Line, f.Text = line, text
					return send(f)
				}); err != nil {
					return err
				}
			}
			if st.IsDir() {
				if err := walk(c); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err = walk(d)
	if err == stop {
		return true, nil
	}
	return false, err
}

func grep(l loc, re *regexp.Regexp, emit func(int, string) error) error {
	f, _, err := l.open(os.O_RDONLY)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGrep))
	if err != nil || bytes.IndexByte(b[:min(len(b), 8192)], 0) >= 0 {
		return nil
	}
	if !utf8.Valid(b) {
		b = []byte(fromWin(b)) // русский текст в старой кодировке тоже должен находиться
	}
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(nil, maxGrep*3)
	found := 0
	for n := 1; s.Scan(); n++ {
		at := re.FindIndex(s.Bytes())
		if at == nil {
			continue
		}
		if err := emit(n, clipAround(s.Text(), at[0])); err != nil {
			return err
		}
		if found++; found >= maxFoundFile {
			break
		}
	}
	return nil
}

// clipAround оставляет от длинной строки часть вокруг находки.
func clipAround(s string, at int) string {
	const before, total = 60, 240
	from := max(0, at-before)
	to := min(len(s), from+total)
	out := strings.ToValidUTF8(s[from:to], "")
	if from > 0 {
		out = "…" + out
	}
	if to < len(s) {
		out += "…"
	}
	return strings.TrimSpace(out)
}

// ---------- миниатюры ----------

const (
	thumbSide   = 256
	thumbBytes  = 10 << 20
	thumbPixels = 40_000_000 // больше — сотни мегабайт памяти на распаковку
)

var thumbSlots = make(chan struct{}, 2)

var errNoThumb = errors.New("миниатюры для этого файла нет")

// Thumb уменьшает картинку до 256 точек по большей стороне.
func (m *Manager) Thumb(ctx context.Context, p string) (data []byte, ctype string, err error) {
	f, st, err := m.Open(p)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	if st.Size() > thumbBytes {
		return nil, "", errNoThumb
	}
	select {
	case thumbSlots <- struct{}{}:
		defer func() { <-thumbSlots }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	c, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil || c.Width < 1 || c.Height < 1 || c.Width > thumbPixels/c.Height {
		return nil, "", errNoThumb
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}
	src, _, err := image.Decode(bufio.NewReader(f))
	if err != nil {
		return nil, "", errNoThumb
	}
	img, opaque := shrink(src, thumbSide)
	var out bytes.Buffer
	if opaque {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 80})
		return out.Bytes(), "image/jpeg", err
	}
	err = png.Encode(&out, img)
	return out.Bytes(), "image/png", err
}

// shrink усредняет до 4×4 точек исходника на одну точку результата: быстро и без заметной ряби.
func shrink(src image.Image, side int) (img *image.NRGBA, opaque bool) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if big := max(w, h); big > side {
		w, h = max(1, w*side/big), max(1, h*side/big)
	}
	img, opaque = image.NewNRGBA(image.Rect(0, 0, w, h)), true
	for y := range h {
		y0, y1 := b.Dy()*y/h, max(b.Dy()*y/h+1, b.Dy()*(y+1)/h)
		for x := range w {
			x0, x1 := b.Dx()*x/w, max(b.Dx()*x/w+1, b.Dx()*(x+1)/w)
			var r, g, bl, a, n uint32
			for yy := y0; yy < y1; yy += max(1, (y1-y0)/4) {
				for xx := x0; xx < x1; xx += max(1, (x1-x0)/4) {
					pr, pg, pb, pa := src.At(b.Min.X+xx, b.Min.Y+yy).RGBA()
					r, g, bl, a, n = r+pr>>8, g+pg>>8, bl+pb>>8, a+pa>>8, n+1
				}
			}
			c := color.NRGBAModel.Convert(color.RGBA{uint8(r / n), uint8(g / n), uint8(bl / n), uint8(a / n)}).(color.NRGBA)
			opaque = opaque && c.A == 255
			img.SetNRGBA(x, y, c)
		}
	}
	return img, opaque
}
