package databases

import (
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	for _, n := range []string{"my-shop", "магазин", "a b", "a`b", `a"b`, "-x"} {
		if !ValidName(n) {
			t.Error("отклонено", n)
		}
	}
	for _, n := range []string{"", "mysql", "Postgres", "a\nb", "a\x00", strings.Repeat("a", 300)} {
		if ValidName(n) {
			t.Error("принято", n)
		}
	}
	if s := quote(MySQL, "a`b"); s != "`a``b`" {
		t.Error(s)
	}
	if s := pgConn(`x' host=evil \`); s != `dbname='x\' host=evil \\'` {
		t.Error(s)
	}
	m := &Manager{BackupDir: "/b"}
	for f, ok := range map[string]bool{"mysql_my-shop_1.sql.gz": true, "mysql_магазин_1.sql.gz": true, "../x.sql.gz": false, "a/b.sql.gz": false, "x.sql": false} {
		if _, err := m.BackupPath(f); (err == nil) != ok {
			t.Error(f, err)
		}
	}
	if s := unsafe.ReplaceAllString("a/../b c", "_"); strings.ContainsAny(s, "/ ") {
		t.Error(s)
	}
}
