package ui

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/binary"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// Редактор Monaco хранится архивом (scripts/monaco.sh) и отдаётся в том же сжатом виде, не распаковываясь в памяти.
//
//go:embed monaco.zip
var monacoZip []byte

var monaco = sync.OnceValue(func() map[string]*zip.File {
	out := map[string]*zip.File{}
	z, err := zip.NewReader(bytes.NewReader(monacoZip), int64(len(monacoZip)))
	if err != nil {
		panic(err) // архив встроен при сборке: повреждённым он быть не может
	}
	for _, f := range z.File {
		out[f.Name] = f
	}
	return out
})

// Monaco отдаёт файлы редактора по адресу /monaco/<версия>/<путь>. Версия в адресе позволяет кэшировать навсегда.
func Monaco(w http.ResponseWriter, r *http.Request) {
	f := monaco()[r.PathValue("path")]
	if f == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	ctype := mime.TypeByExtension(path.Ext(f.Name))
	if ctype == "" {
		ctype = "text/plain; charset=utf-8"
	}
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")
	if f.Method != zip.Deflate || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		rc, err := f.Open()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer rc.Close()
		_, _ = io.Copy(w, rc)
		return
	}
	raw, err := f.OpenRaw()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	// gzip — это тот же поток deflate с заголовком и контрольной суммой, а она в ZIP уже есть
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", strconv.FormatUint(f.CompressedSize64+18, 10))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255})
	_, _ = io.Copy(w, raw)
	tail := binary.LittleEndian.AppendUint32(nil, f.CRC32)
	_, _ = w.Write(binary.LittleEndian.AppendUint32(tail, uint32(f.UncompressedSize64)))
}
