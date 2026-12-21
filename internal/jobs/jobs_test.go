package jobs

import (
	"testing"
	"unicode/utf8"
)

func TestSplitRune(t *testing.T) {
	j := &Job{}
	_, ch, cancel, _ := j.Subscribe()
	defer cancel()
	b := []byte("Да")
	_, _ = j.Write(b[:3])
	_, _ = j.Write(b[3:])
	out := ""
	for len(ch) > 0 {
		c := <-ch
		if !utf8.Valid(c) {
			t.Fatalf("invalid chunk %q", c)
		}
		out += string(c)
	}
	if out != "Да" || j.View().Output != "Да" {
		t.Fatalf("%q %q", out, j.View().Output)
	}
}
