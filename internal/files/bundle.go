package files

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

// уже сжатые форматы повторно не сжимаются
var packed = map[string]bool{".zip": true, ".gz": true, ".bz2": true, ".xz": true, ".zst": true, ".7z": true, ".rar": true,
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".mp3": true, ".mp4": true, ".webm": true, ".woff2": true, ".pdf": true}

// WriteZip отдаёт выбранные объекты архивом без временного файла. Ссылки не раскрываются и пропускаются.
// Недоступные файлы перечисляются внутри архива, чтобы их отсутствие не осталось незамеченным.
func (m *Manager) WriteZip(ctx context.Context, w io.Writer, paths []string) error {
	z := zip.NewWriter(w)
	var lost []string
	var add func(l loc, name string) error
	add = func(l loc, name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := l.lstat()
		if err != nil {
			lost = append(lost, name+": "+err.Error())
			return nil
		}
		if st.Mode()&os.ModeSymlink != 0 {
			lost = append(lost, name+": символическая ссылка")
			return nil
		}
		hdr, err := zip.FileInfoHeader(st)
		if err != nil {
			return err
		}
		hdr.Name = name
		if st.IsDir() {
			hdr.Name += "/"
			if _, err := z.CreateHeader(hdr); err != nil {
				return err
			}
			ns, err := l.names()
			if err != nil {
				lost = append(lost, name+": "+err.Error())
			}
			for _, n := range ns {
				if err := add(l.join(n), name+"/"+n); err != nil {
					return err
				}
			}
			return nil
		}
		f, _, err := l.open(os.O_RDONLY)
		if err != nil {
			lost = append(lost, name+": "+err.Error())
			return nil
		}
		defer f.Close()
		hdr.Method = zip.Deflate
		if packed[strings.ToLower(path.Ext(name))] {
			hdr.Method = zip.Store
		}
		out, err := z.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, &ctxReader{ctx, f})
		return err
	}
	for _, p := range paths {
		l, err := m.entry(p)
		if err != nil {
			return err
		}
		err = add(l, l.base())
		l.Close()
		if err != nil {
			return err
		}
	}
	if len(lost) > 0 {
		out, err := z.Create("НЕ ВОШЛО В АРХИВ.txt")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(out, strings.Join(lost, "\n")+"\n"); err != nil {
			return err
		}
	}
	return z.Close()
}

// CheckPaths проверяет, что все объекты доступны и существуют.
func (m *Manager) CheckPaths(paths []string) error {
	if len(paths) == 0 || len(paths) > MaxList {
		return errors.New("ничего не выбрано")
	}
	for _, p := range paths {
		l, err := m.entry(p)
		if err != nil {
			return errors.New(p + ": " + err.Error())
		}
		ok := l.exists()
		l.Close()
		if !ok {
			return errors.New(p + ": не найден")
		}
	}
	return nil
}
