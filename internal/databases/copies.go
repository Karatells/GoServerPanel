package databases

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"goserverpanel/internal/execx"
)

// DumpOpts — что попадёт в дамп.
type DumpOpts struct {
	Tables    []string `json:"tables"` // в PostgreSQL — со схемой и кавычками
	What      string   `json:"what"`   // пусто — всё, structure, data
	Drop      bool     `json:"drop"`   // удалять объекты перед созданием
	NoOwner   bool     `json:"no_owner"`
	OneRow    bool     `json:"one_row"` // INSERT на каждую строку
	skipEvent bool
}

func (o DumpOpts) args(engine, db string) (string, []string) {
	if engine == MySQL {
		a := []string{"--single-transaction", "--quick"}
		if len(o.Tables) == 0 && o.What != "data" {
			a = append(a, "--routines")
			if !o.skipEvent {
				a = append(a, "--events")
			}
		}
		switch o.What {
		case "structure":
			a = append(a, "--no-data")
		case "data":
			a = append(a, "--no-create-info", "--skip-triggers")
		}
		if !o.Drop {
			a = append(a, "--skip-add-drop-table")
		}
		if o.OneRow {
			a = append(a, "--skip-extended-insert", "--complete-insert")
		}
		return "mysqldump", append(append(a, "--", db), o.Tables...)
	}
	a := []string{}
	switch o.What {
	case "structure":
		a = append(a, "--schema-only")
	case "data":
		a = append(a, "--data-only")
	}
	if o.Drop && o.What != "data" {
		a = append(a, "--clean", "--if-exists")
	}
	if o.NoOwner {
		a = append(a, "--no-owner", "--no-privileges")
	}
	if o.OneRow {
		a = append(a, "--column-inserts")
	}
	for _, t := range o.Tables {
		a = append(a, "--table="+t)
	}
	return "pg_dump", append(a, "-d", pgConn(db))
}

func user(engine string) string {
	if engine == Postgres {
		return "postgres"
	}
	return ""
}

// Dump пишет дамп в out, ход — в log.
func (m *Manager) Dump(ctx context.Context, out, log io.Writer, engine, db string, o DumpOpts) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidName(db) {
		return errors.New("некорректное имя БД")
	}
	cmd, args := o.args(engine, db)
	fmt.Fprintf(log, "→ %s %s\n", cmd, strings.Join(args, " "))
	_, err := m.do(ctx, execx.Opts{Stdout: out, Timeout: dumpTimeout}, engine, cmd, args...)
	return err
}

// load выполняет дамп, сделанный панелью: он доверенный и выполняется с полными правами.
func (m *Manager) load(ctx context.Context, w io.Writer, engine, db string, r io.Reader) error {
	o := execx.Opts{Stdin: r, Stdout: w, Timeout: dumpTimeout}
	var err error
	if engine == MySQL {
		_, err = m.do(ctx, o, engine, "mysql", "--", db)
	} else {
		_, err = m.do(ctx, o, engine, "psql", "-qX", "-o", "/dev/null", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", pgConn(db))
	}
	return err
}

// Restore загружает копию из BackupDir в существующую базу. clean — сначала убрать всё, что в ней есть.
func (m *Manager) Restore(ctx context.Context, w io.Writer, engine, db, file string, clean bool, read func(io.Reader) io.Reader) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidName(db) {
		return errors.New("некорректное имя БД")
	}
	p, err := m.BackupPath(file)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(file, engine+"_") {
		return errors.New("это копия другой СУБД")
	}
	// испорченная копия не должна стоить данных: сначала читаем её до конца
	if clean {
		fmt.Fprintln(w, "Проверка копии…")
		if err := checkGzip(ctx, p); err != nil {
			return fmt.Errorf("копия испорчена, база не изменена: %w", err)
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	var src io.Reader = f
	if read != nil {
		src = read(f)
	}
	gz, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer gz.Close()
	var in io.Reader = gz
	if clean {
		pre, err := m.wipe(ctx, engine, db)
		if err != nil {
			return err
		}
		if in = io.MultiReader(strings.NewReader(pre), gz); engine == MySQL {
			if err := m.exec(ctx, engine, pre); err != nil {
				return err
			}
			in = gz
		}
	}
	return m.load(ctx, w, engine, db, in)
}

func checkGzip(ctx context.Context, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<16)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := gz.Read(buf); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// wipe — команды, после которых база пуста, а права на неё сохранены.
func (m *Manager) wipe(ctx context.Context, engine, db string) (string, error) {
	lit := "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(db) + "'"
	if engine == MySQL {
		out, err := m.sql(ctx, engine, "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = "+lit)
		if err != nil {
			return "", err
		}
		f := strings.Fields(out)
		if len(f) != 2 {
			return "", errors.New("база не найдена")
		}
		q := quote(engine, db)
		return fmt.Sprintf("DROP DATABASE %s; CREATE DATABASE %s CHARACTER SET %s COLLATE %s", q, q, f[0], f[1]), nil
	}
	// Схемы удаляются в той же транзакции, что и загрузка: неудача ничего не меняет.
	return `SET client_min_messages = warning;
DO $gsp$ DECLARE s record; BEGIN
  FOR s IN SELECT nspname FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' LOOP
    EXECUTE format('DROP SCHEMA %I CASCADE', s.nspname);
  END LOOP;
  CREATE SCHEMA public;
  IF current_setting('server_version_num')::int >= 150000 THEN
    ALTER SCHEMA public OWNER TO pg_database_owner;
    GRANT USAGE ON SCHEMA public TO PUBLIC;
  ELSE
    GRANT ALL ON SCHEMA public TO PUBLIC;
  END IF;
END $gsp$;
`, nil
}

// CopyDatabase создаёт базу to и переносит в неё всё содержимое db. grants — повторить права пользователей.
func (m *Manager) CopyDatabase(ctx context.Context, w io.Writer, engine, db, to string, grants bool) (err error) {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if !ValidName(db) || !newRe.MatchString(to) || IsSystem(to) {
		return errors.New("некорректное имя БД (латиница, цифры, _ и -, до 63 символов, первой идёт буква)")
	}
	lit := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'" }
	create := ""
	if engine == MySQL {
		out, err := m.sql(ctx, engine, "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = "+lit(db))
		if err != nil {
			return err
		}
		f := strings.Fields(out)
		if len(f) != 2 {
			return errors.New("база не найдена")
		}
		create = fmt.Sprintf("CREATE DATABASE %s CHARACTER SET %s COLLATE %s", quote(engine, to), f[0], f[1])
	} else {
		pg := strings.ReplaceAll(db, "'", "''")
		out, err := m.sql(ctx, engine, "SELECT quote_ident(pg_get_userbyid(datdba)) || ' ENCODING ' || quote_literal(pg_encoding_to_char(encoding)) || ' LC_COLLATE ' || quote_literal(datcollate) || ' LC_CTYPE ' || quote_literal(datctype) FROM pg_database WHERE datname = '"+pg+"'")
		if err != nil {
			return err
		}
		if out = strings.TrimSpace(out); out == "" {
			return errors.New("база не найдена")
		}
		create = "CREATE DATABASE " + quote(engine, to) + " TEMPLATE template0 OWNER " + out
	}
	if err := m.exec(ctx, engine, create); err != nil {
		return err
	}
	defer func() {
		if err != nil { // недоделанная копия не нужна; имя было свободно, базу создали мы
			_ = m.exec(context.WithoutCancel(ctx), engine, "DROP DATABASE "+quote(engine, to))
		}
	}()
	if err := m.pipe(ctx, w, engine, db, to); err != nil {
		return err
	}
	if !grants {
		return nil
	}
	return m.copyGrants(ctx, engine, db, to)
}

func (m *Manager) pipe(ctx context.Context, w io.Writer, engine, db, to string) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	pr, pw := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := m.Dump(ctx, pw, w, engine, db, DumpOpts{skipEvent: true})
		_ = pw.CloseWithError(err)
		dumped <- err
	}()
	err := m.load(ctx, w, engine, to, pr)
	_ = pr.CloseWithError(errors.New("загрузка остановлена"))
	if err != nil {
		stop()
	}
	if derr := <-dumped; err == nil {
		err = derr
	}
	return err
}

func (m *Manager) copyGrants(ctx context.Context, engine, db, to string) error {
	if engine == Postgres {
		// права внутри базы переносит дамп, здесь — права на саму базу
		q := "SELECT 'GRANT ' || privilege_type || ' ON DATABASE ' || quote_ident('" + to + "') || ' TO ' || CASE WHEN grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(grantee)) END || CASE WHEN is_grantable THEN ' WITH GRANT OPTION' ELSE '' END FROM pg_database, aclexplode(datacl) WHERE datname = '" + strings.ReplaceAll(db, "'", "''") + "'"
		out, err := m.sql(ctx, engine, q)
		if err != nil {
			return err
		}
		if l := lines(out); len(l) > 0 {
			return m.exec(ctx, engine, strings.Join(l, ";\n"))
		}
		return nil
	}
	mask := strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`)
	esc := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'" }
	out, err := m.sql(ctx, engine, fmt.Sprintf("SELECT GROUP_CONCAT(PRIVILEGE_TYPE SEPARATOR ', '), GRANTEE, MAX(IS_GRANTABLE) FROM information_schema.SCHEMA_PRIVILEGES WHERE TABLE_SCHEMA IN (%s, %s) GROUP BY GRANTEE", esc(db), esc(mask.Replace(db))))
	if err != nil {
		return err
	}
	var q []string
	for _, l := range lines(out) {
		f := strings.Split(l, "\t")
		if len(f) != 3 || f[0] == "USAGE" {
			continue
		}
		s := "GRANT " + f[0] + " ON " + quote(engine, mask.Replace(to)) + ".* TO " + f[1]
		if f[2] == "YES" {
			s += " WITH GRANT OPTION"
		}
		q = append(q, s)
	}
	if len(q) == 0 {
		return nil
	}
	return m.exec(ctx, engine, strings.Join(q, ";\n"))
}

var copyRe = regexp.MustCompile(`^(mysql|postgres)_(.+)_\d{8}-\d{6}\.sql\.gz$`)

// Label — имя базы, каким оно стало в имени файла.
func Label(db string) string {
	if r := []rune(db); len(r) > 100 {
		db = string(r[:100])
	}
	return unsafe.ReplaceAllString(db, "_")
}

// Parts разбирает имя файла копии.
func Parts(file string) (engine, label string) {
	if m := copyRe.FindStringSubmatch(file); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

func (m *Manager) DeleteBackup(file string) error {
	p, err := m.BackupPath(file)
	if err != nil {
		return err
	}
	if m.Run.DryRun {
		return errors.New("dry-run: файл не удалён")
	}
	return os.Remove(p)
}

// Room проверяет, что копия базы поместится на диск. size — размер базы.
func (m *Manager) Room(engine, db string, size int64) error {
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return err
	}
	need := size / 2 // сжатый дамп редко больше половины данных
	for _, b := range m.ListBackups() {
		if e, l := Parts(b.File); e == engine && l == Label(db) {
			need = b.Size + b.Size/4
			break
		}
	}
	need += 512 << 20
	var s syscall.Statfs_t
	if err := syscall.Statfs(m.BackupDir, &s); err != nil {
		return err
	}
	if free := int64(s.Bavail) * int64(s.Bsize); free < need {
		return fmt.Errorf("не хватает места для копии: нужно %d МБ, свободно %d МБ на диске с %s", need>>20, free>>20, filepath.Dir(m.BackupDir))
	}
	return nil
}
