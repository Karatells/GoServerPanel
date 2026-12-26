package dbx

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startSSH поднимает свой sshd на случайном порту и пускает на него ключ панели.
func startSSH(t *testing.T) (*SSH, string) {
	t.Helper()
	bin, err := exec.LookPath("sshd")
	if err != nil {
		bin = "/usr/sbin/sshd"
	}
	if _, err := os.Stat(bin); err != nil || os.Geteuid() != 0 {
		t.Skip("нет sshd")
	}
	dir, err := os.MkdirTemp("/root", ".gsp-ssh-test-") // sshd не примет ключи из каталога, доступного другим
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	keys := filepath.Join(dir, "keys")
	pub, err := SSHKey(context.Background(), keys)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := SSHKey(context.Background(), keys); again != pub || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatal(pub)
	}
	_ = os.WriteFile(filepath.Join(dir, "auth"), []byte(pub+"\n"), 0o600)
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "host")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command(bin, "-D", "-e", "-f", "/dev/null", "-p", fmt.Sprint(port), "-h", filepath.Join(dir, "host"), "-o", "ListenAddress=127.0.0.1", "-o", "PidFile=none", "-o", "AuthorizedKeysFile="+filepath.Join(dir, "auth"), "-o", "PasswordAuthentication=no", "-o", "UsePAM=no", "-o", "PermitRootLogin=yes")
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", fmt.Sprint("127.0.0.1:", port)); err == nil {
			c.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return &SSH{Host: "127.0.0.1", Port: port, User: "root"}, keys
}

// Удалённые серверы — те же настоящие, но по TCP: DBX_TCP — порты через запятую в порядке DBX_MYSQL, затем PostgreSQL.
func TestRemote(t *testing.T) {
	ports := strings.Split(os.Getenv("DBX_TCP"), ",")
	if len(ports) < 2 {
		t.Skip("нет DBX_TCP")
	}
	ssh, keys := startSSH(t)
	n := -1
	const user, pass = "gsp_test_rem", `Aa1-p"a\s's#`
	each(t, []string{"CREATE TABLE a (id INT PRIMARY KEY, s VARCHAR(20))", "INSERT INTO a VALUES (1,'раз'),(2,'два')"}, []string{"CREATE TABLE a (id int PRIMARY KEY, s text)", "INSERT INTO a VALUES (1,'раз'),(2,'два')"}, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		n++
		ctx := context.Background()
		var port int
		_, _ = fmt.Sscan(ports[n], &port)
		acc := []string{"DROP USER IF EXISTS '" + user + "'@'%'", "CREATE USER '" + user + "'@'%' IDENTIFIED BY " + Literal(MySQL, pass), "GRANT ALL PRIVILEGES ON `gsp_test_dbx`.* TO '" + user + "'@'%'"}
		drop := "DROP USER '" + user + "'@'%'"
		if eng == Postgres {
			acc = []string{"DROP ROLE IF EXISTS " + user, "CREATE ROLE " + user + " LOGIN PASSWORD " + Literal(Postgres, pass), "GRANT ALL ON DATABASE gsp_test_dbx TO " + user, "GRANT ALL ON SCHEMA public TO " + user, "GRANT ALL ON a TO " + user}
			drop = "DROP OWNED BY " + user
		}
		do := func(q string) {
			t.Helper()
			var err error
			if eng == Postgres {
				p, _ := m.pgPool("gsp_test_dbx")
				_, err = p.Exec(ctx, q)
			} else {
				p, _, _ := m.mysqlPool()
				_, err = p.ExecContext(ctx, q)
			}
			if err != nil {
				t.Fatal(q, err)
			}
		}
		for _, q := range acc {
			do(q)
		}
		defer func() {
			do(drop)
			if eng == Postgres {
				do("DROP ROLE " + user)
			}
		}()
		tls := eng == Postgres || strings.HasSuffix(t.Name(), "my.sock")
		for _, c := range []struct {
			name string
			r    *Remote
			bad  string
		}{
			{"прямо", &Remote{}, ""},
			{"TLS", &Remote{TLS: "require"}, map[bool]string{false: "TLS"}[tls]},
			{"TLS с проверкой", &Remote{TLS: "verify"}, "T"},
			{"SSH", &Remote{SSH: ssh, KeyDir: keys}, ""},
			{"SSH и TLS", &Remote{SSH: ssh, KeyDir: keys, TLS: "require"}, map[bool]string{false: "TLS"}[tls]},
			{"SSH без ключа", &Remote{SSH: ssh, KeyDir: t.TempDir()}, "Permission denied"},
			{"чужой пароль", &Remote{Pass: "нет"}, "не пустил"},
		} {
			r := c.r
			r.Engine, r.Host, r.Port, r.User = eng, "127.0.0.1", port, user
			if r.Pass == "" {
				r.Pass = pass
			}
			if err := r.Check(); err != nil {
				t.Fatal(err)
			}
			rm := &Manager{Remote: r, PGUser: user}
			v, err := rm.Ping(ctx)
			if c.bad != "" {
				if err == nil || !strings.Contains(ErrText(err), c.bad) && !strings.Contains(strings.ToLower(ErrText(err)), "certificate") {
					t.Errorf("%s: ждали ошибку %q: %v", c.name, c.bad, err)
				}
				rm.Close()
				continue
			}
			if err != nil || v == "" {
				t.Errorf("%s: %v", c.name, err)
				rm.Close()
				continue
			}
			if p, err := rm.Rows(ctx, eng, Query{Ref: ref("a"), Limit: 10}); err != nil || len(p.Rows) != 2 {
				t.Errorf("%s: строки %+v %v", c.name, p, err)
			}
			if _, err := rm.ConfFile(ctx, eng); err == nil {
				t.Error("доступ к файлам настроек")
			}
			// загрузка дампа без права создавать пользователей
			sql := "CREATE TABLE b (id int); INSERT INTO b VALUES (1); DROP TABLE b;"
			if _, err := rm.ImportSQL(ctx, eng, ImportSQL{DB: "gsp_test_dbx"}, strings.NewReader(sql), &bytes.Buffer{}, func(int64) {}); err != nil && eng == MySQL {
				t.Errorf("%s: загрузка %v", c.name, err)
			}
			// отмена долгого запроса останавливает его и на дальнем сервере
			c2, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			start := time.Now()
			_, err = rm.strs(c2, eng, "gsp_test_dbx", map[string]string{MySQL: "SELECT SLEEP(20)", Postgres: "SELECT pg_sleep(20)"}[eng])
			cancel()
			if err == nil || time.Since(start) > 4*time.Second {
				t.Errorf("%s: отмена %v %v", c.name, err, time.Since(start))
			}
			// программы: дамп
			tool := map[string][]string{MySQL: {"mysqldump", "gsp_test_dbx", "a"}, Postgres: {"pg_dump", "-t", "a", "-d", "gsp_test_dbx"}}[eng]
			if _, err := exec.LookPath(tool[0]); err == nil {
				pre, env, done, err := r.Tool(ctx)
				if err != nil {
					t.Fatal(err)
				}
				x := exec.Command(tool[0], append(pre, tool[1:]...)...)
				x.Env = append(os.Environ(), env...)
				out, err := x.CombinedOutput()
				done()
				if err != nil || !strings.Contains(string(out), "раз") {
					t.Errorf("%s: дамп %v %s", c.name, err, clip(string(out), 500))
				}
			}
			rm.Close()
		}
	})
}

func TestRemoteCheck(t *testing.T) {
	for _, r := range []*Remote{{Engine: MySQL, Host: "-oProxyCommand=x", User: "a"}, {Engine: MySQL, Host: "a b", User: "a"}, {Engine: "x", Host: "h", User: "a"}, {Engine: MySQL, Host: "h"}, {Engine: MySQL, Host: "h", User: "a", Port: 70000}, {Engine: MySQL, Host: "h", User: "a", CA: "x"}, {Engine: MySQL, Host: "h", User: "a", SSH: &SSH{Host: "-l", User: "r"}}, {Engine: MySQL, Host: "h", User: "a", SSH: &SSH{Host: "h", User: "-r"}}, {Engine: MySQL, Host: "h", User: "a\nx"}} {
		if r.Check() == nil {
			t.Errorf("принято %s %s", r.Host, r.User)
		}
	}
	r := &Remote{Engine: Postgres, Host: " [::1] ", User: "a"}
	if err := r.Check(); err != nil || r.addr() != "[::1]:5432" {
		t.Error(err, r.addr())
	}
}
