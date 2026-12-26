// Package databases: управление MySQL/MariaDB и PostgreSQL через штатные CLI (mysql, psql).
// Все идентификаторы строго валидируются, пароли — только из безопасного алфавита.
package databases

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"goserverpanel/internal/execx"
)

const dumpTimeout = 12 * time.Hour

const (
	MySQL    = "mysql"
	Postgres = "postgres"
)

var (
	identRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,31}$`)
	passRe  = regexp.MustCompile(`^[A-Za-z0-9!@#%^*_+=.,:-]{8,64}$`)
	newRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)
	fileRe  = regexp.MustCompile(`^[\p{L}\p{N}_.-]+\.sql\.gz$`)
	unsafe  = regexp.MustCompile(`[^\p{L}\p{N}_.-]+`)
)

// Допустимые сопоставления (collation → charset).
var mysqlCollations = map[string]bool{
	"utf8mb4_unicode_ci": true, "utf8mb4_general_ci": true, "utf8mb4_0900_ai_ci": true,
	"utf8mb4_bin": true, "utf8_general_ci": true, "latin1_swedish_ci": true,
}

var systemDBs = map[string]bool{
	"information_schema": true, "mysql": true, "performance_schema": true, "sys": true,
	"postgres": true, "template0": true, "template1": true,
}

type Manager struct {
	Run       *execx.Runner
	BackupDir string
	// Remote готовит запуск программ для удалённого сервера: первые аргументы, окружение и уборка.
	Remote func(ctx context.Context) (pre, env []string, done func(), err error)
}

// do запускает mysql, mysqldump, psql или pg_dump для нужного сервера.
func (m *Manager) do(ctx context.Context, o execx.Opts, engine, name string, args ...string) (string, error) {
	return m.with(ctx, o, engine, name, args, m.Run.Do)
}

func (m *Manager) with(ctx context.Context, o execx.Opts, engine, name string, args []string, run func(context.Context, execx.Opts, string, ...string) (string, error)) (string, error) {
	o.User = user(engine)
	if m.Remote != nil {
		if !execx.Exists(name) {
			return "", fmt.Errorf("на сервере с панелью нет программы %s: установите пакет %s", name, map[string]string{MySQL: "mariadb-client", Postgres: "postgresql-client"}[engine])
		}
		pre, env, done, err := m.Remote(ctx)
		if err != nil {
			return "", err
		}
		defer done()
		o.User, o.Env, args = "", env, append(pre, args...)
	}
	return run(ctx, o, name, args...)
}

type Status struct {
	Installed bool `json:"installed"`
}

type User struct {
	Name string `json:"name"`
	Host string `json:"host,omitempty"`
}

type Backup struct {
	File string    `json:"file"`
	Base string    `json:"base"` // имя базы, как оно записано в имени файла
	Size int64     `json:"size"`
	Time time.Time `json:"time"`
}

func ValidIdent(s string) bool { return identRe.MatchString(s) && !systemDBs[strings.ToLower(s)] }

// ValidName — имя уже существующей базы. Её могла создать не панель: допустимы дефис, пробел, кириллица, кавычки.
func ValidName(s string) bool {
	return s != "" && len(s) <= 256 && !IsSystem(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// IsSystem — служебная база: в ней права и пароли.
func IsSystem(s string) bool { return systemDBs[strings.ToLower(s)] }

func quote(engine, name string) string {
	if engine == MySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// pgConn — имя базы для psql и pg_dump: имя со знаком «=» они приняли бы за строку подключения.
func pgConn(name string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(name) + "'"
}

func ValidPassword(s string) bool { return passRe.MatchString(s) }

func GeneratePassword() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) Status() map[string]Status {
	return map[string]Status{
		MySQL:    {Installed: execx.Exists("mysql")},
		Postgres: {Installed: execx.Exists("psql")},
	}
}

// Install устанавливает сервер СУБД через apt и включает его в автозагрузку.
func (m *Manager) Install(ctx context.Context, w io.Writer, engine string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	pkgs, svc := []string{"mariadb-server", "mariadb-client"}, "mariadb"
	if engine == Postgres {
		pkgs, svc = []string{"postgresql", "postgresql-client"}, "postgresql"
	}
	o := execx.Opts{Stdout: w}
	fmt.Fprintln(w, "→ apt-get update")
	if _, err := m.Run.Do(ctx, o, "apt-get", "update"); err != nil {
		return err
	}
	fmt.Fprintln(w, "→ apt-get install", strings.Join(pkgs, " "))
	if _, err := m.Run.Do(ctx, o, "apt-get", append([]string{"install", "-y"}, pkgs...)...); err != nil {
		return err
	}
	fmt.Fprintln(w, "→ systemctl enable --now", svc)
	_, err := m.Run.Do(ctx, o, "systemctl", "enable", "--now", svc)
	return err
}

func checkEngine(e string) error {
	if e != MySQL && e != Postgres {
		return fmt.Errorf("неизвестная СУБД %q", e)
	}
	return nil
}

func (m *Manager) sql(ctx context.Context, engine, q string) (string, error) {
	name, args := "mysql", []string{"-N", "-B", "-e", q}
	if engine == Postgres {
		name, args = "psql", []string{"-tAX", "-c", q}
	}
	return m.with(ctx, execx.Opts{Timeout: 2 * time.Minute}, engine, name, args, m.Run.QueryOpts)
}

// exec — изменяющий запрос (учитывает dry-run). SQL передаётся через stdin,
// чтобы пароли не попадали в журнал и список процессов.
func (m *Manager) exec(ctx context.Context, engine, q string) error {
	o := execx.Opts{Stdin: strings.NewReader(q + ";\n")}
	var err error
	if engine == MySQL {
		_, err = m.do(ctx, o, engine, "mysql", "-N", "-B")
	} else {
		_, err = m.do(ctx, o, engine, "psql", "-v", "ON_ERROR_STOP=1", "-tAX")
	}
	return err
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (m *Manager) ListDatabases(ctx context.Context, engine string) ([]string, error) {
	if err := checkEngine(engine); err != nil {
		return nil, err
	}
	q := "SHOW DATABASES"
	if engine == Postgres {
		q = "SELECT datname FROM pg_database WHERE NOT datistemplate"
	}
	out, err := m.sql(ctx, engine, q)
	if err != nil {
		return nil, err
	}
	res := []string{}
	for _, l := range lines(out) {
		if !systemDBs[strings.ToLower(l)] {
			res = append(res, l)
		}
	}
	sort.Strings(res)
	return res, nil
}

func (m *Manager) ListUsers(ctx context.Context, engine string) ([]User, error) {
	if err := checkEngine(engine); err != nil {
		return nil, err
	}
	res := []User{}
	if engine == MySQL {
		out, err := m.sql(ctx, engine, "SELECT User, Host FROM mysql.user WHERE User NOT IN ('root','mysql.sys','mysql.session','mysql.infoschema','mariadb.sys','debian-sys-maint','')")
		if err != nil {
			return nil, err
		}
		for _, l := range lines(out) {
			f := strings.Fields(l)
			if len(f) == 2 {
				res = append(res, User{Name: f[0], Host: f[1]})
			}
		}
		return res, nil
	}
	out, err := m.sql(ctx, engine, "SELECT rolname FROM pg_roles WHERE rolcanlogin AND rolname NOT LIKE 'pg\\_%' AND rolname <> 'postgres'")
	if err != nil {
		return nil, err
	}
	for _, l := range lines(out) {
		res = append(res, User{Name: l})
	}
	return res, nil
}

func (m *Manager) CreateUser(ctx context.Context, engine, name, pass string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidIdent(name) {
		return fmt.Errorf("некорректное имя пользователя (латиница/цифры/_, до 32 символов)")
	}
	if !ValidPassword(pass) {
		return fmt.Errorf("пароль: 8–64 символа из набора A-Za-z0-9!@#%%^*_+=.,:-")
	}
	if engine == MySQL {
		return m.exec(ctx, engine, fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s'", name, pass))
	}
	return m.exec(ctx, engine, fmt.Sprintf(`CREATE ROLE "%s" LOGIN PASSWORD '%s'`, name, pass))
}

func (m *Manager) DropUser(ctx context.Context, engine, name string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidIdent(name) {
		return fmt.Errorf("некорректное имя пользователя")
	}
	if engine == MySQL {
		return m.exec(ctx, engine, fmt.Sprintf("DROP USER '%s'@'localhost'", name))
	}
	return m.exec(ctx, engine, fmt.Sprintf(`DROP ROLE "%s"`, name))
}

// CreateDatabase создаёт БД; collation (MySQL) или encoding (PG) берутся из белого списка.
func (m *Manager) CreateDatabase(ctx context.Context, engine, name, collation, owner string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !newRe.MatchString(name) || IsSystem(name) {
		return fmt.Errorf("некорректное имя БД (латиница, цифры, _ и -, до 63 символов, первой идёт буква)")
	}
	if engine == MySQL {
		if collation == "" {
			collation = "utf8mb4_unicode_ci"
		}
		if !mysqlCollations[collation] {
			return fmt.Errorf("кодировка %q не поддерживается", collation)
		}
		charset, _, _ := strings.Cut(collation, "_")
		return m.exec(ctx, engine, fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET %s COLLATE %s", name, charset, collation))
	}
	own := ""
	if owner != "" {
		if !ValidIdent(owner) {
			return fmt.Errorf("некорректный владелец")
		}
		own = fmt.Sprintf(` OWNER "%s"`, owner)
	}
	return m.exec(ctx, engine, fmt.Sprintf(`CREATE DATABASE "%s"%s ENCODING 'UTF8' TEMPLATE template0`, name, own))
}

func (m *Manager) DropDatabase(ctx context.Context, engine, name string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidName(name) {
		return fmt.Errorf("некорректное имя БД")
	}
	return m.exec(ctx, engine, "DROP DATABASE "+quote(engine, name))
}

func (m *Manager) Grant(ctx context.Context, engine, db, user string) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidName(db) || !ValidIdent(user) {
		return fmt.Errorf("некорректные имена")
	}
	if engine == MySQL {
		// в GRANT знаки _ и % подстановочные: права на my_db получила бы и база myXdb
		mask := strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(db)
		if err := m.exec(ctx, engine, fmt.Sprintf("GRANT ALL PRIVILEGES ON %s.* TO '%s'@'localhost'", quote(engine, mask), user)); err != nil {
			return err
		}
		return m.exec(ctx, engine, "FLUSH PRIVILEGES")
	}
	return m.exec(ctx, engine, fmt.Sprintf(`GRANT ALL PRIVILEGES ON DATABASE %s TO "%s"`, quote(engine, db), user))
}

// Backup делает gzip-дамп в BackupDir и возвращает имя файла. tables — только эти таблицы; в PostgreSQL имена уже со схемой и кавычками.
func (m *Manager) Backup(ctx context.Context, w io.Writer, engine, db string, tables ...string) (string, error) {
	if err := checkEngine(engine); err != nil {
		return "", err
	}
	if !ValidName(db) {
		return "", fmt.Errorf("некорректное имя БД")
	}
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return "", err
	}
	label := db
	if len(tables) > 0 {
		label += "." + strings.ReplaceAll(tables[0], `"`, "")
	}
	name := fmt.Sprintf("%s_%s_%s.sql.gz", engine, Label(label), time.Now().Format("20060102-150405"))
	path := filepath.Join(m.BackupDir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	gz := gzip.NewWriter(f)
	err = m.Dump(ctx, gz, w, engine, db, DumpOpts{Tables: tables, Drop: true})
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return name, nil
}

func (m *Manager) BackupPath(file string) (string, error) {
	if !fileRe.MatchString(file) {
		return "", fmt.Errorf("некорректное имя файла")
	}
	return filepath.Join(m.BackupDir, file), nil
}

func (m *Manager) ListBackups() []Backup {
	res := []Backup{}
	ents, _ := os.ReadDir(m.BackupDir)
	for _, e := range ents {
		if e.IsDir() || !fileRe.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil {
			_, base := Parts(e.Name())
			res = append(res, Backup{Base: base, File: e.Name(), Size: info.Size(), Time: info.ModTime()})
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Time.After(res[j].Time) })
	return res
}
