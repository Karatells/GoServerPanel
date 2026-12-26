package dbx

import (
	"archive/zip"
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync/atomic"
)

// Source — файл для загрузки: сжатый распаковывается на ходу. Read считает прочитанное с диска.
type Source struct {
	io.Reader
	Name string // имя без расширения сжатия
	Size int64
	n    atomic.Int64
	stop []func()
}

func (s *Source) Done() int64 { return s.n.Load() }

func (s *Source) Close() {
	for i := len(s.stop) - 1; i >= 0; i-- {
		s.stop[i]()
	}
	s.stop = nil
}

type counter struct {
	r io.Reader
	s *Source
}

func (c counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.s.n.Add(int64(n))
	return n, err
}

type counterAt struct {
	r io.ReaderAt
	s *Source
}

func (c counterAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.s.n.Add(int64(n))
	return n, err
}

// OpenSource открывает файл; f закрывает Close.
func OpenSource(f *os.File, name string) (*Source, error) {
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	s := &Source{Size: st.Size(), Name: name, stop: []func(){func() { f.Close() }}}
	fail := func(err error) (*Source, error) { s.Close(); return nil, err }
	head := make([]byte, 6)
	n, _ := f.ReadAt(head, 0)
	head = head[:n]
	is := func(m string) bool { return strings.HasPrefix(string(head), m) }
	cut := func(ext string) {
		if strings.HasSuffix(strings.ToLower(s.Name), ext) {
			s.Name = s.Name[:len(s.Name)-len(ext)]
		}
	}
	switch {
	case is("\x1f\x8b"):
		g, err := gzip.NewReader(bufio.NewReaderSize(counter{f, s}, 1<<16))
		if err != nil {
			return fail(err)
		}
		cut(".gz")
		s.Reader = g
	case is("BZh"):
		cut(".bz2")
		s.Reader = bzip2.NewReader(bufio.NewReaderSize(counter{f, s}, 1<<16))
	case is("\xfd7zXZ\x00"), is("\x28\xb5\x2f\xfd"):
		tool, ext := "xz", ".xz"
		if head[0] == 0x28 {
			tool, ext = "zstd", ".zst"
		}
		if _, err := exec.LookPath(tool); err != nil {
			return fail(fmt.Errorf("на сервере нет программы %s: установите её или распакуйте файл сами", tool))
		}
		cmd := exec.Command(tool, "-dc")
		cmd.Stdin = counter{f, s}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return fail(err)
		}
		if err := cmd.Start(); err != nil {
			return fail(err)
		}
		cut(ext)
		s.stop = append(s.stop, func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		s.Reader = &waited{r: out, cmd: cmd}
	case is("PK\x03\x04"):
		z, err := zip.NewReader(counterAt{f, s}, st.Size())
		if err != nil {
			return fail(err)
		}
		var pick *zip.File
		for _, e := range z.File {
			b := path.Base(e.Name)
			ext := strings.ToLower(path.Ext(b))
			if e.FileInfo().IsDir() || strings.HasPrefix(b, ".") || strings.HasPrefix(e.Name, "__MACOSX/") || !strings.Contains(".sql.csv.tsv.txt.json.jsonl.ndjson.", ext+".") || ext == "" {
				continue
			}
			if pick != nil {
				return fail(errors.New("в архиве несколько файлов: распакуйте его и загрузите нужный"))
			}
			pick = e
		}
		if pick == nil {
			return fail(errors.New("в архиве нет файла .sql, .csv или .json"))
		}
		r, err := pick.Open()
		if err != nil {
			return fail(err)
		}
		s.stop = append(s.stop, func() { r.Close() })
		s.Reader, s.Name = r, path.Base(pick.Name)
	default:
		s.Reader = counter{f, s}
	}
	return s, nil
}

// waited: обрыв распаковки должен быть ошибкой, а не концом файла.
type waited struct {
	r   io.Reader
	cmd *exec.Cmd
	err error
}

func (w *waited) Read(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.r.Read(p)
	if err == io.EOF {
		if e := w.cmd.Wait(); e != nil {
			err = errors.New("файл повреждён: распаковка прервалась")
		}
		w.err = err
	}
	return n, err
}
