package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ---------- кодировки ----------

const (
	encUTF8 = "utf-8"
	encBOM  = "utf-8-bom"
	encWin  = "windows-1251"
)

// верхняя половина Windows-1251; U+FFFD — незанятый код 0x98
var win1251 = []rune("ЂЃ‚ѓ„…†‡€‰Љ‹ЊЌЋЏђ‘’“”•–—\ufffd™љ›њќћџ\u00a0ЎўЈ¤Ґ¦§Ё©Є«¬\u00ad®Ї°±Ііґµ¶·ё№є»јЅѕїАБВГДЕЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯабвгдежзийклмнопрстуфхцчшщъыьэюя")

var win1251Back = func() map[rune]byte {
	m := map[rune]byte{}
	for i, r := range win1251 {
		if r != utf8.RuneError {
			m[r] = byte(0x80 + i)
		}
	}
	return m
}()

func decodeText(b []byte) (text, enc string, err error) {
	if bytes.IndexByte(b, 0) >= 0 {
		return "", "", errors.New("двоичный файл нельзя редактировать — скачайте его")
	}
	if rest, ok := bytes.CutPrefix(b, []byte("\xef\xbb\xbf")); ok && utf8.Valid(rest) {
		return string(rest), encBOM, nil
	}
	if utf8.Valid(b) {
		return string(b), encUTF8, nil
	}
	if bytes.IndexByte(b, 0x98) >= 0 {
		return "", "", errors.New("кодировка файла не распознана — скачайте его")
	}
	return fromWin(b), encWin, nil
}

func fromWin(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		if c < 0x80 {
			s.WriteByte(c)
		} else {
			s.WriteRune(win1251[c-0x80])
		}
	}
	return s.String()
}

func encodeText(s, enc string) ([]byte, error) {
	switch enc {
	case "", encUTF8:
		return []byte(s), nil
	case encBOM:
		return append([]byte("\xef\xbb\xbf"), s...), nil
	case encWin:
		out := make([]byte, 0, len(s))
		line := 1
		for _, r := range s {
			c, ok := win1251Back[r]
			switch {
			case r < 0x80:
				c = byte(r)
			case !ok:
				return nil, errors.New("строка " + strconv.Itoa(line) + ": символа «" + string(r) + "» нет в Windows-1251. Уберите его или сохраните файл в UTF-8")
			}
			if r == '\n' {
				line++
			}
			out = append(out, c)
		}
		return out, nil
	}
	return nil, errors.New("неизвестная кодировка")
}

// ---------- конец файла ----------

const tailMax = 512 << 10

// Tail — кусок журнала. From — откуда читать в следующий раз.
type Tail struct {
	Text  string `json:"text"`
	From  int64  `json:"from"`
	Size  int64  `json:"size"`
	Reset bool   `json:"reset"` // файл укоротили или часть пропущена: показанное раньше устарело
}

// Tail читает последние lines строк, а при from >= 0 — то, что добавилось после этого места.
func (m *Manager) Tail(p string, from int64, lines int) (Tail, error) {
	f, st, err := m.Open(p)
	if err != nil {
		return Tail{}, err
	}
	defer f.Close()
	t := Tail{Size: st.Size()}
	start := from
	if from < 0 || from > t.Size || t.Size-from > tailMax {
		start, t.Reset = max(0, t.Size-tailMax), true
	}
	b, err := io.ReadAll(io.NewSectionReader(f, start, t.Size-start))
	if err != nil {
		return t, err
	}
	t.From = start + int64(len(b))
	if t.Reset {
		if start > 0 { // первая строка почти наверняка обрезана
			if i := bytes.IndexByte(b, '\n'); i >= 0 {
				b = b[i+1:]
			}
		}
		for i, n := len(b)-1, 0; i >= 0; i-- {
			if b[i] == '\n' && i != len(b)-1 {
				if n++; n >= lines {
					b = b[i+1:]
					break
				}
			}
		}
	}
	if !utf8.Valid(b) {
		// символ мог попасть на границу чтения: остаток придёт в следующий раз
		cut := len(b)
		for i := 1; i <= 3 && i <= len(b); i++ {
			if c := b[len(b)-i]; c >= 0xc0 && !utf8.FullRune(b[len(b)-i:]) {
				cut = len(b) - i
				break
			}
		}
		if utf8.Valid(b[:cut]) && cut < len(b) {
			t.From -= int64(len(b) - cut)
			b = b[:cut]
		} else {
			b = bytes.ToValidUTF8(b, []byte("�"))
		}
	}
	t.Text = string(bytes.ReplaceAll(b, []byte{0}, []byte("·")))
	return t, nil
}

// ---------- проверка синтаксиса ----------

// Problem — замечание проверки. Line = 0, если строка неизвестна.
type Problem struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

var phpErr = regexp.MustCompile(`(?m)^(?:PHP )?((?:Parse|Fatal) error: .*?) in .*? on line (\d+)`)

// CheckPHP проверяет текст командой php -l. Код не выполняется, процесс работает от nobody.
func CheckPHP(ctx context.Context, text string) (*Problem, error) {
	r, err := filter(ctx, strings.NewReader(text), "php", "-n", "-d", "display_errors=1", "-d", "log_errors=0", "-l")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, 64<<10))
	if m := phpErr.FindSubmatch(out); m != nil {
		n, _ := strconv.Atoi(string(m[2]))
		return &Problem{n, string(m[1])}, nil
	}
	return nil, err
}

// ---------- просмотр в браузере ----------

// ViewTypes — что можно показать прямо в панели. HTML сюда не входит: файлы сайтов считаются чужими.
var ViewTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif",
	".bmp": "image/bmp", ".ico": "image/x-icon", ".svg": "image/svg+xml",
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".m4a": "audio/mp4", ".flac": "audio/flac",
	".pdf": "application/pdf",
}
