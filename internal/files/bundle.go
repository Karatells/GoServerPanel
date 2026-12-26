package files

import (
	"context"
	"errors"
	"io"
	"strings"
)

// WriteZip отдаёт выбранные объекты архивом без временного файла. Ссылки сохраняются как ссылки.
// Недоступные файлы перечисляются внутри архива, чтобы их отсутствие не осталось незамеченным.
func (m *Manager) WriteZip(ctx context.Context, w io.Writer, paths []string) error {
	k := &packer{m: m, ctx: ctx}
	return k.run(&listedZip{newZipSink(w, 6), k}, paths)
}

// listedZip дописывает в конец перечень того, что не вошло.
type listedZip struct {
	zipSink
	k *packer
}

func (z *listedZip) Close() error {
	if len(z.k.lost) > 0 {
		out, err := z.Create("НЕ ВОШЛО В АРХИВ.txt")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(out, strings.Join(z.k.lost, "\n")+"\n"); err != nil {
			return err
		}
	}
	return z.zipSink.Close()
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
