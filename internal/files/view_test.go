package files

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestEncodings(t *testing.T) {
	b := newBox(t)
	for enc, raw := range map[string]string{encUTF8: "привет", encBOM: "\xef\xbb\xbfпривет", encWin: "\xef\xf0\xe8\xe2\xe5\xf2"} {
		p := b.put("f", raw)
		s, got, tag, err := b.m.Read(p)
		if err != nil || s != "привет" || got != enc {
			t.Fatal(enc, s, got, err)
		}
		if _, err := b.m.Write(p, s, enc, tag); err != nil {
			t.Fatal(err)
		}
		b.want("f", raw)
	}
	if _, err := b.m.Write(b.p("f"), "a\n→", encWin, ""); err == nil || !strings.Contains(err.Error(), "строка 2") {
		t.Fatal(err)
	}
	all := make([]byte, 0, 255)
	for i := 1; i < 256; i++ {
		if i != 0x98 {
			all = append(all, byte(i))
		}
	}
	back, err := encodeText(fromWin(all), encWin)
	if err != nil || string(back) != string(all) {
		t.Fatal("таблица Windows-1251 необратима", err)
	}
}

func TestTail(t *testing.T) {
	b := newBox(t)
	p := b.put("a.log", strings.Repeat("строка\n", 5000)+"конец\n")
	r, err := b.m.Tail(p, -1, 3)
	if err != nil || r.Text != "строка\nстрока\nконец\n" || !r.Reset {
		t.Fatalf("%q %v", r.Text, err)
	}
	add := func(s string) {
		f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		_, _ = f.WriteString(s)
		f.Close()
	}
	add("но\xd0") // половина буквы: ждём вторую
	r, _ = b.m.Tail(p, r.From, 3)
	if r.Text != "но" || r.Reset {
		t.Fatalf("%q", r.Text)
	}
	add("\xb2\n")
	if r, _ = b.m.Tail(p, r.From, 3); r.Text != "в\n" {
		t.Fatalf("%q", r.Text)
	}
	b.put("a.log", "заново\n") // ротация
	if r, _ = b.m.Tail(p, r.From, 3); r.Text != "заново\n" || !r.Reset {
		t.Fatalf("%q", r.Text)
	}
}

func TestCheckPHP(t *testing.T) {
	if _, err := exec.LookPath("php"); err != nil {
		t.Skip("нет php")
	}
	if p, err := CheckPHP(context.Background(), "<?php\necho 1;\n"); p != nil || err != nil {
		t.Fatal(p, err)
	}
	if p, err := CheckPHP(context.Background(), "<?php\necho 1\necho 2;\n"); p == nil || p.Line != 3 || err != nil {
		t.Fatal(p, err)
	}
}
