package dbx

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// Удалённые серверы: прямое подключение, TLS или SSH-туннель.

type SSH struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
}

// Remote — адрес и способ подключения.
type Remote struct {
	Engine string `json:"engine"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	User   string `json:"user"`
	Pass   string `json:"-"`
	DB     string `json:"db,omitempty"`  // PostgreSQL: база для входа, если postgres закрыта
	TLS    string `json:"tls,omitempty"` // пусто — без шифрования, require — без проверки имени, verify — с проверкой
	CA     string `json:"ca,omitempty"`  // свой центр сертификации, PEM
	SSH    *SSH   `json:"ssh,omitempty"`

	KeyDir string `json:"-"` // ключ SSH панели и список известных серверов

	mu     sync.Mutex
	last   string // последнее сообщение ssh об ошибке
	lastAt time.Time
}

var (
	addrRe    = regexp.MustCompile(`^[A-Za-z0-9:]([A-Za-z0-9._:-]{0,253}[A-Za-z0-9])?$`)
	sshUserRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
)

// Check проверяет поля и подставляет обычные порты.
func (r *Remote) Check() error {
	port := func(p *int, def int) error {
		if *p == 0 {
			*p = def
		}
		if *p < 1 || *p > 65535 {
			return errors.New("порт — число от 1 до 65535")
		}
		return nil
	}
	r.Host, r.User = strings.Trim(strings.TrimSpace(r.Host), "[]"), strings.TrimSpace(r.User)
	switch {
	case r.Engine != MySQL && r.Engine != Postgres:
		return errors.New("выберите MySQL или PostgreSQL")
	case !addrRe.MatchString(r.Host):
		return errors.New("некорректный адрес сервера")
	case r.User == "" || len(r.User) > 128 || strings.ContainsAny(r.User, "\r\n\x00") || strings.ContainsAny(r.Pass, "\r\n\x00") || strings.ContainsAny(r.DB, "\r\n\x00"):
		return errors.New("укажите пользователя базы")
	case r.TLS != "" && r.TLS != "require" && r.TLS != "verify":
		return errors.New("неизвестный режим TLS")
	}
	if r.CA != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(r.CA)) {
		return errors.New("сертификат центра должен быть в формате PEM")
	}
	if r.SSH != nil {
		r.SSH.Host, r.SSH.User = strings.Trim(strings.TrimSpace(r.SSH.Host), "[]"), strings.TrimSpace(r.SSH.User)
		if !addrRe.MatchString(r.SSH.Host) || !sshUserRe.MatchString(r.SSH.User) {
			return errors.New("некорректный адрес или пользователь SSH")
		}
		if err := port(&r.SSH.Port, 22); err != nil {
			return err
		}
	}
	return port(&r.Port, map[string]int{MySQL: 3306, Postgres: 5432}[r.Engine])
}

func (r *Remote) addr() string { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }

func (r *Remote) tls() *tls.Config {
	if r.TLS == "" {
		return nil
	}
	c := &tls.Config{ServerName: r.Host, MinVersion: tls.VersionTLS12}
	if r.CA != "" {
		c.RootCAs = x509.NewCertPool()
		c.RootCAs.AppendCertsFromPEM([]byte(r.CA))
	}
	if r.TLS == "require" {
		c.InsecureSkipVerify = true
	}
	return c
}

func (r *Remote) dial(ctx context.Context) (net.Conn, error) {
	if r.SSH == nil {
		c, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", r.addr())
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	return r.dialSSH(ctx)
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.b.Len() < 4096 {
		s.b.Write(p)
	}
	return len(p), nil
}

func (s *syncBuf) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.b.String())
}

// sshErr заменяет «соединение разорвано» причиной из сообщения ssh.
func (r *Remote) sshErr(err error) error {
	var my *mysql.MySQLError
	var pg *pgconn.PgError
	if err == nil || r == nil || r.SSH == nil || errors.As(err, &my) || errors.As(err, &pg) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	for i := 0; i < 10; i++ { // ssh завершается чуть позже, чем рвётся связь
		r.mu.Lock()
		t, at := r.last, r.lastAt
		r.mu.Unlock()
		if t != "" && time.Since(at) < 15*time.Second {
			return errors.New("SSH: " + t)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// dialSSH соединяется через ssh -W: байты идут по сокету, к другому концу которого подключён процесс ssh.
func (r *Remote) dialSSH(ctx context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "ssh"), os.NewFile(uintptr(fds[1]), "ssh")
	defer mine.Close()
	defer theirs.Close()
	conn, err := net.FileConn(mine)
	if err != nil {
		return nil, err
	}
	errs := &syncBuf{}
	cmd := exec.Command("ssh", "-T", "-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile="+filepath.Join(r.KeyDir, "known_hosts"), "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=30", "-o", "LogLevel=ERROR",
		"-i", filepath.Join(r.KeyDir, "id_ed25519"), "-p", strconv.Itoa(r.SSH.Port), "-l", r.SSH.User, "-W", r.addr(), "--", r.SSH.Host)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = theirs, theirs, errs
	if err := cmd.Start(); err != nil {
		conn.Close()
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		if t := errs.text(); err != nil && t != "" {
			r.mu.Lock()
			r.last, r.lastAt = t, time.Now()
			r.mu.Unlock()
		}
	}()
	return conn, nil
}

// SSHKey возвращает открытый ключ панели; при первом обращении создаёт пару.
func SSHKey(ctx context.Context, dir string) (string, error) {
	p := filepath.Join(dir, "id_ed25519")
	if _, err := os.Stat(p); os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		if out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "goserverpanel", "-f", p).CombinedOutput(); err != nil {
			return "", fmt.Errorf("ключ SSH не создан: %w: %s", err, bytes.TrimSpace(out))
		}
	}
	b, err := os.ReadFile(p + ".pub")
	return strings.TrimSpace(string(b)), err
}

func (r *Remote) mysql(c *mysql.Config) {
	c.Net, c.Addr, c.User, c.Passwd = "tcp", r.addr(), r.User, r.Pass
	c.Timeout = 15 * time.Second
	c.TLS = r.tls()
	c.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) { return r.dial(ctx) }
}

// Ping подключается и сообщает версию сервера.
func (m *Manager) Ping(ctx context.Context) (string, error) {
	q := "SELECT VERSION()"
	if m.Remote.Engine == Postgres {
		q = "SELECT 'PostgreSQL ' || current_setting('server_version')"
	}
	l, err := m.strs(ctx, m.Remote.Engine, "postgres", q)
	if err != nil {
		return "", err
	}
	return l[0][0], nil
}

// Tool готовит запуск mysql, mysqldump, psql или pg_dump для этого сервера: пароль — файлом или в окружении, не в аргументах.
// Для SSH на время работы открывается местный порт.
func (r *Remote) Tool(ctx context.Context) (pre, env []string, done func(), err error) {
	host, port, stops := r.Host, r.Port, []func(){}
	done = func() {
		for _, f := range stops {
			f()
		}
	}
	defer func() {
		if err != nil {
			done()
		}
	}()
	if r.SSH != nil {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, nil, done, err
		}
		stops = append(stops, func() { _ = l.Close() })
		go r.forward(l)
		host, port = "127.0.0.1", l.Addr().(*net.TCPAddr).Port
	}
	dir, err := os.MkdirTemp("", "gsp-db-")
	if err != nil {
		return nil, nil, done, err
	}
	stops = append(stops, func() { _ = os.RemoveAll(dir) })
	ca := ""
	if r.CA != "" {
		ca = filepath.Join(dir, "ca.pem")
		if err = os.WriteFile(ca, []byte(r.CA), 0o600); err != nil {
			return nil, nil, done, err
		}
	}
	// имя сертификата сверять не с чем: туннель ведёт на 127.0.0.1, а сервер уже проверен ключом SSH
	verify := r.TLS == "verify" && r.SSH == nil
	if r.Engine == Postgres {
		mode := "disable"
		if verify {
			mode = "verify-full"
			if ca == "" {
				ca = "/etc/ssl/certs/ca-certificates.crt"
			}
		} else if r.TLS != "" {
			mode, ca = "require", ""
		}
		db := r.DB
		if db == "" {
			db = "postgres"
		}
		env = []string{"PGHOST=" + host, "PGPORT=" + strconv.Itoa(port), "PGUSER=" + r.User, "PGPASSWORD=" + r.Pass, "PGDATABASE=" + db, "PGSSLMODE=" + mode, "PGCONNECT_TIMEOUT=15", "PGPASSFILE=/dev/null", "PGSERVICEFILE=/dev/null"}
		if ca != "" {
			env = append(env, "PGSSLROOTCERT="+ca)
		}
		return nil, env, done, nil
	}
	q := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	s := "[client]\nprotocol = tcp\nhost = " + q(host) + "\nport = " + strconv.Itoa(port) + "\nuser = " + q(r.User) + "\npassword = " + q(r.Pass) + "\ndefault-character-set = utf8mb4\n"
	v, _ := exec.CommandContext(ctx, "mysql", "--version").Output()
	maria := bytes.Contains(v, []byte("MariaDB"))
	switch {
	case maria && r.TLS == "":
		s += "skip-ssl\n"
	case maria && verify:
		s += "ssl\nssl-verify-server-cert\n"
	case maria:
		s += "ssl\nskip-ssl-verify-server-cert\n"
	case r.TLS == "":
		s += "ssl-mode = DISABLED\nget-server-public-key\n"
	case verify:
		s += "ssl-mode = VERIFY_IDENTITY\n"
		if ca == "" {
			ca = "/etc/ssl/certs/ca-certificates.crt"
		}
	default:
		s += "ssl-mode = REQUIRED\n"
	}
	if ca != "" && verify {
		s += "ssl-ca = " + q(ca) + "\n"
	}
	p := filepath.Join(dir, "my.cnf")
	if err = os.WriteFile(p, []byte(s), 0o600); err != nil {
		return nil, nil, done, err
	}
	return []string{"--defaults-file=" + p}, nil, done, nil
}

func (r *Remote) forward(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			s, err := r.dial(ctx)
			cancel()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(s, c); _ = s.Close() }()
			_, _ = io.Copy(c, s)
		}()
	}
}
