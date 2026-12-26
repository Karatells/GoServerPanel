package files

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"goserverpanel/internal/jobs"
)

type box struct {
	t    *testing.T
	m    *Manager
	root string
}

func newBox(t *testing.T) *box {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "www")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	m := New([]string{root})
	m.TrashDir, m.UploadDir = filepath.Join(base, "data", "trash"), filepath.Join(base, "data", "uploads")
	return &box{t, m, m.Roots()[0]}
}

func (b *box) p(rel string) string { return filepath.Join(b.root, rel) }

func (b *box) put(rel, text string) string {
	b.t.Helper()
	_ = os.MkdirAll(filepath.Dir(b.p(rel)), 0o755)
	if err := os.WriteFile(b.p(rel), []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
	return b.p(rel)
}

func (b *box) want(rel, text string) {
	b.t.Helper()
	got, err := os.ReadFile(b.p(rel))
	if err != nil || string(got) != text {
		b.t.Errorf("%s: %q %v, ожидалось %q", rel, got, err, text)
	}
}

func (b *box) gone(rel string) {
	b.t.Helper()
	if _, err := os.Lstat(b.p(rel)); err == nil {
		b.t.Errorf("%s не должен существовать", rel)
	}
}

func (b *box) do(op Op) ([]Conflict, error) {
	b.t.Helper()
	c, err := b.m.Check(&op)
	if err != nil || len(c) > 0 {
		return c, err
	}
	return nil, b.m.Exec(context.Background(), op, func(jobs.Progress) {}, io.Discard)
}

func (b *box) must(op Op) {
	b.t.Helper()
	if c, err := b.do(op); err != nil || len(c) > 0 {
		b.t.Fatalf("%+v: %v %v", op, c, err)
	}
	b.noTemp()
}

// noTemp — после любой операции не должно остаться временных файлов.
func (b *box) noTemp() {
	b.t.Helper()
	_ = filepath.WalkDir(b.root, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), tmpPrefix) {
			b.t.Errorf("остался временный файл %s", p)
		}
		return nil
	})
}

func TestCopyMoveConflicts(t *testing.T) {
	b := newBox(t)
	a := b.put("src/a.txt", "new")
	b.put("src/dir/x", "x-new")
	b.put("src/dir/sub/y", "y")
	b.put("dst/a.txt", "old")
	b.put("dst/dir/x", "x-old")
	b.put("dst/dir/keep", "keep")
	dir := b.p("src/dir")

	c, err := b.do(Op{Action: "copy", Paths: []string{a, dir}, Dest: b.p("dst")})
	if err != nil || len(c) != 2 || c[0].Options[0] != "replace" || c[1].Options[0] != "merge" {
		t.Fatalf("совпадения: %+v %v", c, err)
	}
	b.want("dst/a.txt", "old")

	b.must(Op{Action: "copy", Paths: []string{a, dir}, Dest: b.p("dst"), Decisions: map[string]string{a: "rename", dir: "merge_skip"}})
	b.want("dst/a.txt", "old")
	b.want("dst/a (копия).txt", "new")
	b.want("dst/dir/x", "x-old")
	b.want("dst/dir/sub/y", "y")

	b.must(Op{Action: "move", Paths: []string{a, dir}, Dest: b.p("dst"), Decisions: map[string]string{a: "replace", dir: "merge"}})
	b.want("dst/a.txt", "new")
	b.want("dst/dir/x", "x-new")
	b.want("dst/dir/keep", "keep")
	b.gone("src/a.txt")
	b.gone("src/dir")

	// пропущенное при переносе остаётся на месте
	s := b.put("src/dir/x", "again")
	b.must(Op{Action: "move", Paths: []string{dir}, Dest: b.p("dst"), Decisions: map[string]string{dir: "merge_skip"}})
	if got, _ := os.ReadFile(s); string(got) != "again" {
		t.Error("пропущенный файл потерян")
	}

	// копия рядом с оригиналом
	b.must(Op{Action: "copy", Paths: []string{b.p("dst/a.txt")}, Dest: b.p("dst")})
	b.want("dst/a (копия 2).txt", "new")

	for _, op := range []Op{
		{Action: "copy", Paths: []string{b.p("dst")}, Dest: b.p("dst/dir")},
		{Action: "move", Paths: []string{b.p("dst")}, Dest: b.p("dst")},
		{Action: "move", Paths: []string{b.p("dst/a.txt")}, Dest: b.p("dst")},
		{Action: "copy", Paths: []string{b.root}, Dest: b.p("dst")},
		{Action: "copy", Paths: []string{"/etc/passwd"}, Dest: b.p("dst")},
		{Action: "copy", Paths: []string{b.p("dst/a.txt")}, Dest: "/tmp"},
		{Action: "wipe", Paths: []string{b.p("dst/a.txt")}},
	} {
		if _, err := b.do(op); err == nil {
			t.Errorf("должно быть запрещено: %+v", op)
		}
	}
}

func TestCopyKeepsLinksAndDropsSuid(t *testing.T) {
	b := newBox(t)
	b.put("d/f", "1")
	if err := os.Chmod(b.p("d/f"), 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", b.p("d/link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(b.p("d/fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Mkdir(b.p("to"), 0o755)
	_, err := b.do(Op{Action: "copy", Paths: []string{b.p("d")}, Dest: b.p("to")})
	if err == nil || !strings.Contains(err.Error(), "fifo") {
		t.Errorf("о канале нужно сообщить: %v", err)
	}
	st, err := os.Stat(b.p("to/d/f"))
	if err != nil || st.Mode() != 0o755 {
		t.Errorf("режим копии: %v %v", st.Mode(), err)
	}
	if l, err := os.Readlink(b.p("to/d/link")); err != nil || l != "/etc/passwd" {
		t.Errorf("ссылка должна остаться ссылкой: %q %v", l, err)
	}
	// удаление ссылки не трогает цель
	b.must(Op{Action: "delete", Paths: []string{b.p("to")}})
	b.gone("to")
	if _, err := os.Stat("/etc/passwd"); err != nil {
		t.Fatal(err)
	}
}

func TestCancel(t *testing.T) {
	b := newBox(t)
	f := b.put("big", strings.Repeat("x", 4<<20))
	_ = os.Mkdir(b.p("to"), 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	op := Op{Action: "copy", Paths: []string{f}, Dest: b.p("to")}
	r := &run{ctx: ctx}
	d, err := b.m.dest(op.Dest)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r.report = func(jobs.Progress) { cancel() } // первый вызов — до чтения данных
	if err := b.m.transferOne(r, op, f, d); !errors.Is(err, context.Canceled) {
		t.Fatalf("ожидалась отмена: %v", err)
	}
	b.gone("to/big")
	b.noTemp()
}

// Каталог подменили ссылкой наружу уже после проверки пути: писать за корень нельзя.
func TestSwappedDirectory(t *testing.T) {
	b := newBox(t)
	out := t.TempDir()
	b.put("site/f", "1")
	l, err := b.m.at(b.p("site/f"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Rename(b.p("site"), b.p("moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, b.p("site")); err != nil {
		t.Fatal(err)
	}
	if err := put(l, strings.NewReader("evil"), 0o644, nil); err == nil {
		t.Error("запись через подменённый каталог должна быть отклонена")
	}
	if err := l.with("d").mkdir(0o755); err == nil {
		t.Error("создание каталога должно быть отклонено")
	}
	if err := (&run{ctx: context.Background()}).remove(l); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("появились файлы вне корня: %v", ents)
	}
}

func TestPerms(t *testing.T) {
	b := newBox(t)
	b.put("s/a", "1")
	b.put("s/d/b", "2")
	b.put("other", "3")
	if err := os.Symlink(b.p("other"), b.p("s/link")); err != nil {
		t.Fatal(err)
	}
	b.must(Op{Action: "perms", Paths: []string{b.p("s")}, FileMode: "600", DirMode: "750", Recursive: true})
	for rel, want := range map[string]os.FileMode{"s": 0o750, "s/d": 0o750, "s/a": 0o600, "s/d/b": 0o600, "other": 0o644} {
		if st, _ := os.Stat(b.p(rel)); st.Mode().Perm() != want {
			t.Errorf("%s: %v, ожидалось %v", rel, st.Mode().Perm(), want)
		}
	}
	if err := os.Link(b.p("other"), b.p("s/hard")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.do(Op{Action: "perms", Paths: []string{b.p("s/hard")}, FileMode: "666"}); err == nil {
		t.Error("жёсткая ссылка: права менять нельзя")
	}
	for _, op := range []Op{{FileMode: "4755"}, {FileMode: "9"}, {}, {Owner: "нет-такого"}} {
		op.Action, op.Paths = "perms", []string{b.p("s")}
		if _, err := b.do(op); err == nil {
			t.Errorf("некорректные права приняты: %+v", op)
		}
	}
}

func TestTrash(t *testing.T) {
	b := newBox(t)
	b.put("s/a", "1")
	b.put("s/d/b", "22")
	b.must(Op{Action: "trash", Paths: []string{b.p("s")}, User: "admin"})
	b.gone("s")
	list, err := b.m.Trash()
	if err != nil || len(list) != 1 || list[0].Path != b.p("s") || list[0].Size != 3 || list[0].User != "admin" || !list[0].IsDir {
		t.Fatalf("%+v %v", list, err)
	}
	b.put("s/a", "другой")
	c, err := b.m.Restore(context.Background(), list[0].ID, "")
	if err != nil || c == nil {
		t.Fatalf("ожидалось совпадение: %v %v", c, err)
	}
	if c, err := b.m.Restore(context.Background(), list[0].ID, "rename"); err != nil || c != nil {
		t.Fatal(c, err)
	}
	b.want("s/a", "другой")
	b.want("s (копия)/d/b", "22")
	if list, _ := b.m.Trash(); len(list) != 0 {
		t.Errorf("корзина не пуста: %+v", list)
	}

	// прежний каталог исчез — создаётся заново
	b.must(Op{Action: "trash", Paths: []string{b.p("s/a")}})
	b.must(Op{Action: "delete", Paths: []string{b.p("s")}})
	list, _ = b.m.Trash()
	if _, err := b.m.Restore(context.Background(), list[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	b.want("s/a", "другой")

	b.must(Op{Action: "trash", Paths: []string{b.p("s/a")}})
	if n, err := b.m.PurgeOlder(time.Hour); n != 0 || err != nil {
		t.Errorf("свежее удалено: %d %v", n, err)
	}
	if n, err := b.m.PurgeOlder(0); n != 1 || err != nil {
		t.Errorf("очистка: %d %v", n, err)
	}
	if err := b.m.Purge("../../etc"); err == nil {
		t.Error("номер корзины не проверяется")
	}
}

// Корзину в разрешённом каталоге мог подложить владелец сайта.
func TestForeignTrashIsIgnored(t *testing.T) {
	b := newBox(t)
	if err := os.Mkdir(b.p(trashName), 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(b.p(trashName), 0o777)
	b.put(trashName+"/0123456789abcdef/item", "x")
	b.put(trashName+"/0123456789abcdef/meta.json", `{"path":"`+b.p("x")+`"}`)
	if list, _ := b.m.Trash(); len(list) != 0 {
		t.Errorf("чужая корзина прочитана: %+v", list)
	}
	if ents, _, _ := b.m.List(b.root); len(ents) != 0 {
		t.Errorf("служебный каталог виден: %+v", ents)
	}
	if _, _, _, err := b.m.Read(b.p(trashName + "/0123456789abcdef/item")); err == nil {
		t.Error("служебный каталог доступен")
	}
}

func TestEditConflict(t *testing.T) {
	b := newBox(t)
	p := b.put("a.php", "1")
	_ = os.Chmod(p, 0o640)
	_, _, tag, err := b.m.Read(p)
	if err != nil {
		t.Fatal(err)
	}
	next, err := b.m.Write(p, "22", "", tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Write(p, "333", "", tag); !errors.Is(err, ErrChanged) {
		t.Errorf("чужая правка затёрта: %v", err)
	}
	if _, err := b.m.Write(p, "333", "", next); err != nil {
		t.Error(err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("права изменились: %v", st.Mode())
	}
	if err := b.m.Create(p); !errors.Is(err, ErrExists) {
		t.Errorf("создание поверх файла: %v", err)
	}
	b.want("a.php", "333")
	b.noTemp()
}

func TestUpload(t *testing.T) {
	b := newBox(t)
	u, c, err := b.m.StartUpload(b.root, "new/dir/a.bin", 6, "")
	if err != nil || c != nil {
		t.Fatal(c, err)
	}
	if n, err := b.m.UploadChunk(u.ID, 0, strings.NewReader("abcd")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := b.m.UploadChunk(u.ID, 5, strings.NewReader("f")); err == nil {
		t.Error("дыра в данных принята")
	}
	if _, _, err := b.m.FinishUpload(u.ID, ""); err == nil {
		t.Error("неполный файл принят")
	}
	b.gone("new/dir/a.bin")
	if ents, _, _ := b.m.List(b.p("new/dir")); len(ents) != 0 {
		t.Errorf("временный файл виден: %+v", ents)
	}
	// повтор части после обрыва
	if n, err := b.m.UploadChunk(u.ID, 2, strings.NewReader("cdef")); n != 6 || err != nil {
		t.Fatal(n, err)
	}
	if s, err := b.m.UploadState(u.ID); err != nil || s.Received != 6 {
		t.Fatal(s, err)
	}
	if _, _, err := b.m.FinishUpload(u.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.want("new/dir/a.bin", "abcdef")

	if _, c, err := b.m.StartUpload(b.root, "new/dir/a.bin", 1, ""); err != nil || c == nil {
		t.Errorf("совпадение не замечено: %v %v", c, err)
	}
	u, _, err = b.m.StartUpload(b.root, "new/dir/a.bin", 1, "replace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.UploadChunk(u.ID, 0, strings.NewReader("zz")); err == nil {
		t.Error("лишние данные приняты")
	}
	if err := b.m.CancelUpload(u.ID); err != nil {
		t.Fatal(err)
	}
	b.want("new/dir/a.bin", "abcdef")
	b.noTemp()
	b.m.MaxUpload = 10
	for _, rel := range []string{"../x", "a//b", "/abs", tmpPrefix + "x", ""} {
		if _, _, err := b.m.StartUpload(b.root, rel, 1, ""); err == nil {
			t.Errorf("имя %q принято", rel)
		}
	}
	if _, _, err := b.m.StartUpload(b.root, "big", 11, ""); err == nil {
		t.Error("предел размера не действует")
	}
}

func TestZip(t *testing.T) {
	b := newBox(t)
	b.put("s/a.txt", "1")
	b.put("s/d/b.txt", "2")
	_ = os.Symlink("/etc/passwd", b.p("s/link"))
	_ = syscall.Mkfifo(b.p("s/pipe"), 0o600)
	var buf bytes.Buffer
	if err := b.m.WriteZip(context.Background(), &buf, []string{b.p("s")}); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range z.File {
		got[f.Name] = true
		if f.Name == "s/link" && (f.Mode()&os.ModeSymlink == 0 || f.UncompressedSize64 != uint64(len("/etc/passwd"))) {
			t.Error("ссылка должна остаться ссылкой, а не содержимым цели")
		}
	}
	if !got["s/a.txt"] || !got["s/d/b.txt"] || !got["s/link"] || got["s/pipe"] || !got["НЕ ВОШЛО В АРХИВ.txt"] {
		t.Errorf("%v", got)
	}
}

// Владелец нового файла — владелец каталога, иначе сайт не сможет его менять.
func TestOwnerInherited(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("нужен root")
	}
	b := newBox(t)
	b.put("src/f", "1")
	_ = os.Mkdir(b.p("site"), 0o755)
	if err := os.Chown(b.p("site"), 33, 33); err != nil {
		t.Skip(err)
	}
	if err := b.m.Create(b.p("site/new")); err != nil {
		t.Fatal(err)
	}
	if err := b.m.Mkdir(b.p("site/dir")); err != nil {
		t.Fatal(err)
	}
	b.must(Op{Action: "copy", Paths: []string{b.p("src")}, Dest: b.p("site")})
	u, _, err := b.m.StartUpload(b.p("site"), "x/up", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.m.FinishUpload(u.ID, ""); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"new", "dir", "src", "src/f", "x", "x/up"} {
		st, err := os.Stat(b.p("site/" + rel))
		if err != nil {
			t.Fatal(err)
		}
		if uid, gid := owner(st); uid != 33 || gid != 33 {
			t.Errorf("%s: владелец %d:%d", rel, uid, gid)
		}
	}
}

// Перенос между файловыми системами и корзина рядом с файлами.
func TestOtherFilesystem(t *testing.T) {
	shm, err := os.MkdirTemp("/dev/shm", "gsp")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(shm)
	b := newBox(t)
	a, _ := os.Stat(b.root)
	if c, _ := os.Stat(shm); device(a) == device(c) {
		t.Skip("одна файловая система")
	}
	b.m.SetRoots(append(b.m.Roots(), shm))
	b.put("d/f", "1")
	b.must(Op{Action: "move", Paths: []string{b.p("d")}, Dest: shm})
	b.gone("d")
	if got, _ := os.ReadFile(filepath.Join(shm, "d/f")); string(got) != "1" {
		t.Fatal("файл не перенесён")
	}
	b.must(Op{Action: "trash", Paths: []string{filepath.Join(shm, "d")}})
	if _, err := os.Stat(filepath.Join(shm, trashName)); err != nil {
		t.Error("корзина должна быть на той же файловой системе")
	}
	list, _ := b.m.Trash()
	if len(list) != 1 {
		t.Fatal(list)
	}
	if _, err := b.m.Restore(context.Background(), list[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(shm, "d/f")); string(got) != "1" {
		t.Error("не восстановлено")
	}
}
