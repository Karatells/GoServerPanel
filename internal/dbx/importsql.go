package dbx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// Загрузка дампа SQL. Файл недоверенный: MySQL получает его от временного пользователя с правами на одну базу,
// PostgreSQL — от владельца базы; команды psql и чтение файлов сервера отклоняются.

type ImportSQL struct {
	DB       string `json:"db"`
	Only     string `json:"only"`     // база внутри дампа, если их несколько
	Continue bool   `json:"continue"` // после ошибки идти дальше
}

type ImportResult struct {
	Done    int64    `json:"done"`
	Failed  int64    `json:"failed"`
	Skipped []string `json:"skipped"`
	Keeper  string   `json:"keeper,omitempty"` // учётная запись, от имени которой работают загруженные процедуры и триггеры
}

const maxStmt = 256 << 20

// dump читает команды из потока.
type dump struct {
	r    io.Reader
	sp   *splitter
	buf  []byte
	pos  int
	line int
	eof  bool
	step int
}

func newDump(engine string, r io.Reader) *dump {
	sp := newSplitter(engine)
	sp.brief = true
	return &dump{r: r, sp: sp, line: 1, step: 1 << 20}
}

func (d *dump) more() error {
	if d.pos > 0 {
		d.buf = d.buf[:copy(d.buf, d.buf[d.pos:])]
		d.pos = 0
	}
	if len(d.buf) > maxStmt {
		return fmt.Errorf("строка %d: команда длиннее %d МБ", d.line, maxStmt>>20)
	}
	n := max(d.step, len(d.buf)) // удвоение: длинную команду не разбираем заново на каждом куске
	old := len(d.buf)
	d.buf = append(d.buf, make([]byte, n)...)
	k, err := io.ReadFull(d.r, d.buf[old:])
	d.buf = d.buf[:old+k]
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		d.eof = true
		return nil
	}
	return err
}

func (d *dump) skipTo(end int) {
	d.line += bytes.Count(d.buf[d.pos:end], []byte("\n"))
	d.pos = end
}

// next возвращает команду или строку psql (начинается с «\»). io.EOF — конец.
func (d *dump) next() (st Stmt, meta string, err error) {
	for {
		if d.sp.engine == Postgres {
			for d.pos < len(d.buf) {
				t := lex(Postgres, d.buf, d.pos)
				if t.end == len(d.buf) && !d.eof || t.kind != tkSpace && t.kind != tkComment {
					break
				}
				d.skipTo(t.end)
			}
			if d.pos < len(d.buf) && d.buf[d.pos] == '\\' {
				i := bytes.IndexByte(d.buf[d.pos:], '\n')
				if i < 0 && d.eof {
					i = len(d.buf) - d.pos
				}
				if i >= 0 {
					meta = string(bytes.TrimSpace(d.buf[d.pos : d.pos+i]))
					st.Line = d.line
					d.skipTo(d.pos + i)
					return st, meta, nil
				}
				if err := d.more(); err != nil {
					return st, "", err
				}
				continue
			}
		}
		delim := d.sp.delim
		x, ok, more := d.sp.next(d.buf, d.pos, d.eof)
		if more {
			d.sp.delim = delim // кусок будет прочитан ещё раз
			if err := d.more(); err != nil {
				return st, "", err
			}
			continue
		}
		if !ok {
			return st, "", io.EOF
		}
		x.Line = d.line + bytes.Count(d.buf[d.pos:x.from], []byte("\n"))
		for i := range x.toks {
			x.toks[i].start -= x.from
			x.toks[i].end -= x.from
		}
		d.skipTo(x.end)
		return x, "", nil
	}
}

// copyData — строки после COPY … FROM stdin до «\.».
type copyData struct {
	d       *dump
	begun   bool
	done    bool
	partial bool // предыдущая порция кончилась посреди строки
}

func (c *copyData) Read(p []byte) (int, error) {
	d := c.d
	for !c.done {
		if !c.begun { // остаток строки с самой командой
			if i := bytes.IndexByte(d.buf[d.pos:], '\n'); i >= 0 {
				d.skipTo(d.pos + i + 1)
				c.begun = true
				continue
			}
		} else {
			b := d.buf[d.pos:]
			i := bytes.IndexByte(b, '\n')
			if i >= 0 || d.eof && len(b) > 0 {
				line := b
				if i >= 0 {
					line = b[:i+1]
				}
				if !c.partial && string(bytes.TrimRight(line, "\r\n")) == `\.` {
					d.skipTo(d.pos + len(line))
					break
				}
				n := copy(p, line)
				c.partial = n < len(line)
				d.skipTo(d.pos + n)
				return n, nil
			}
		}
		if d.eof {
			c.done = true
			return 0, fmt.Errorf("строка %d: данные COPY обрываются", d.line)
		}
		if err := d.more(); err != nil {
			c.done = true
			return 0, err
		}
	}
	c.done = true
	return 0, io.EOF
}

type importer struct {
	res  ImportResult
	skip map[string]bool
	out  io.Writer
}

func (x *importer) skipped(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	if !x.skip[s] {
		x.skip[s] = true
		x.res.Skipped = append(x.res.Skipped, s)
		fmt.Fprintln(x.out, "Пропущено:", s)
	}
}

func (x *importer) failed(line int, err error, st *Stmt, goOn bool) error {
	e := fmt.Errorf("строка %d: %s\n%s", line, ErrText(err), clip(st.Text, 300))
	if !goOn {
		return e
	}
	if x.res.Failed++; x.res.Failed <= 100 {
		fmt.Fprintln(x.out, "Ошибка,", e)
	}
	return nil
}

// ImportSQL выполняет дамп в базе. progress вызывается после каждой команды.
func (m *Manager) ImportSQL(ctx context.Context, engine string, o ImportSQL, r io.Reader, out io.Writer, progress func(done int64)) (*ImportResult, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	if o.DB == "" {
		return nil, errors.New("не указана база")
	}
	d := newDump(engine, r)
	if err := d.more(); err != nil {
		return nil, err
	}
	d.buf = bytes.TrimPrefix(d.buf, []byte("\ufeff"))
	if bytes.HasPrefix(d.buf, []byte("PGDMP")) {
		return nil, errors.New("это дамп PostgreSQL в двоичном виде: сделайте его командой pg_dump без -Fc")
	}
	if len(d.buf) > 1 && (d.buf[0] == 0xff && d.buf[1] == 0xfe || d.buf[0] == 0xfe && d.buf[1] == 0xff) {
		return nil, errors.New("файл в UTF-16: сохраните его в UTF-8")
	}
	x := &importer{skip: map[string]bool{}, out: out, res: ImportResult{Skipped: []string{}}}
	var err error
	if engine == MySQL {
		err = m.importMySQL(ctx, o, d, x, progress)
	} else {
		err = m.importPG(ctx, o, d, x, progress)
	}
	return &x.res, ctxErr(ctx, err)
}

// ---------- MySQL ----------

var (
	definerRe = regexp.MustCompile("(?i)\\bDEFINER\\s*=\\s*(?:CURRENT_USER(?:\\s*\\(\\s*\\))?|(?:`(?:[^`]|``)*`|'(?:[^']|'')*'|\"[^\"]*\"|[\\w$.-]+)\\s*@\\s*(?:`(?:[^`]|``)*`|'(?:[^']|'')*'|\"[^\"]*\"|[\\w$.%-]+))")
	hintRe    = regexp.MustCompile(`^/\*M?!\d*\s*`)
	serverRe  = regexp.MustCompile(`(?i)gtid_purged|sql_log_bin|gtid_mode|@@global|\bset\s+(global|persist)\b`)
	useRe     = regexp.MustCompile("(?i)^USE\\s+(`(?:[^`]|``)+`|[^\\s;]+)")
)

// plainHead — начало команды без обёртки /*!40000 … */.
func plainHead(s string) string {
	s = strings.TrimSpace(clip(s, 400))
	for hintRe.MatchString(s) {
		s = strings.TrimSpace(hintRe.ReplaceAllString(s, ""))
	}
	return strings.ToUpper(strings.Join(strings.Fields(strings.NewReplacer("*/", " ", "/*!", " ").Replace(s)), " "))
}

func stripDefiner(s string) string {
	n := min(len(s), 4000)
	if loc := definerRe.FindStringIndex(s[:n]); loc != nil {
		return s[:loc[0]] + s[loc[1]:]
	}
	return s
}

func importUser(db string) string {
	h := sha256.Sum256([]byte(db))
	return "gsp_import_" + hex.EncodeToString(h[:4])
}

func (m *Manager) importMySQL(ctx context.Context, o ImportSQL, d *dump, x *importer, progress func(int64)) error {
	pool, kill, err := m.mysqlPool()
	if err != nil {
		return err
	}
	root := func(ctx context.Context, q string) error { _, err := pool.ExecContext(ctx, q); return err }
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	user, pass := importUser(o.DB), "Aa1-"+hex.EncodeToString(b)
	host := "localhost"
	if m.Remote != nil {
		host = "%"
	}
	acc := Literal(MySQL, user) + "@" + Literal(MySQL, host)
	own := false // на хостинге своих пользователей не создать: грузим от имени самого подключения, лишних прав у него нет
	mask := strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(o.DB)
	for _, q := range []string{"CREATE USER IF NOT EXISTS " + acc + " IDENTIFIED BY '" + pass + "'", "ALTER USER " + acc + " IDENTIFIED BY '" + pass + "' ACCOUNT UNLOCK", "GRANT ALL PRIVILEGES ON " + Quote(MySQL, mask) + ".* TO " + acc} {
		if err := root(ctx, q); err != nil {
			if n := myErr(err); m.Remote != nil && (n == 1227 || n == 1044 || n == 1142 || n == 1410) {
				own = true
				break
			}
			return fmt.Errorf("временный пользователь: %w", err)
		}
	}
	defer func() { // остаётся, только если от его имени работают загруженные процедуры, триггеры или представления
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if own {
			return
		}
		def := Literal(MySQL, user+"@"+host)
		var n sql.NullInt64
		err := pool.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM information_schema.VIEWS WHERE DEFINER = "+def+") + (SELECT COUNT(*) FROM information_schema.ROUTINES WHERE DEFINER = "+def+") + (SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE DEFINER = "+def+") + (SELECT COUNT(*) FROM information_schema.EVENTS WHERE DEFINER = "+def+")").Scan(&n)
		if err == nil && n.Int64 == 0 {
			_ = root(ctx, "DROP USER "+acc)
			return
		}
		_ = root(ctx, "ALTER USER "+acc+" ACCOUNT LOCK")
		x.res.Keeper = user
	}()

	cfg := m.mysqlConfig()
	if !own {
		cfg.User, cfg.Passwd = user, pass
	}
	cfg.DBName, cfg.MaxAllowedPacket, cfg.ClientFoundRows = o.DB, 0, false
	delete(cfg.Params, "sql_mode")
	cn, err := mysql.NewConnector(cfg)
	if err != nil {
		return err
	}
	db := sql.OpenDB(cn)
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var id int64
	if err := c.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { killMySQL(kill, id) })
	defer stop()
	if _, err := c.ExecContext(ctx, "SET SESSION foreign_key_checks=0, autocommit=0"); err != nil {
		return err
	}

	// При включённом двоичном журнале MySQL 8 не даёт создавать триггеры и функции без SUPER.
	trusted := false
	trust := func() {
		var bin, ok int
		if trusted || pool.QueryRowContext(ctx, "SELECT @@log_bin, @@log_bin_trust_function_creators").Scan(&bin, &ok) != nil || bin == 0 || ok == 1 {
			return
		}
		trusted = root(ctx, "SET GLOBAL log_bin_trust_function_creators=1") == nil
	}
	defer func() {
		if trusted {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = root(ctx, "SET GLOBAL log_bin_trust_function_creators=0")
		}
	}()

	first, mine, work := "", true, false
	for {
		st, _, err := d.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if u := useRe.FindStringSubmatch(strings.TrimSpace(clip(st.Text, 400))); u != nil {
			name := unquoteIdent(u[1])
			if first == "" {
				if first = strOr(o.Only, name); work && o.Only == "" { // таблицы уже шли без USE: дальше чужая база
					first = o.DB
				}
			}
			if mine = name == first; !mine {
				x.skipped("база %s: дамп содержит несколько баз, загружается только %s", name, first)
			}
			continue
		}
		if !mine {
			continue
		}
		q := st.Text
		if h := plainHead(clip(q, 400)); !strings.HasPrefix(h, "SET") && !strings.HasPrefix(h, "CREATE DATABASE") && !strings.HasPrefix(h, "CREATE SCHEMA") && h != "" {
			work = true
		}
		if len(q) < 1<<16 {
			h := plainHead(q)
			f := strings.Fields(h + " - -")
			switch {
			case serverRe.MatchString(clip(q, 400)) && !strings.HasPrefix(h, "INSERT") && !strings.HasPrefix(h, "REPLACE") && f[0] != "CREATE":
				x.skipped("настройки сервера (GLOBAL, GTID)")
				continue
			case (f[0] == "CREATE" || f[0] == "DROP" || f[0] == "ALTER") && (f[1] == "DATABASE" || f[1] == "SCHEMA"):
				x.skipped("создание и удаление баз")
				continue
			case f[0] == "GRANT" || f[0] == "REVOKE" || f[0] == "FLUSH" || (f[0] == "CREATE" || f[0] == "ALTER" || f[0] == "DROP") && (f[1] == "USER" || f[1] == "ROLE"):
				x.skipped("пользователи и права")
				continue
			case f[0] == "CREATE" || f[0] == "ALTER" || strings.HasPrefix(h, "DEFINER"):
				q = stripDefiner(q)
				if strings.Contains(h, " TRIGGER ") || strings.Contains(h, " FUNCTION ") || strings.Contains(h, " PROCEDURE ") {
					trust()
				}
			}
		}
		if _, err := c.ExecContext(ctx, q); err != nil {
			if ctx.Err() != nil || errors.Is(err, mysql.ErrInvalidConn) {
				return err
			}
			if err := x.failed(st.Line, err, &st, o.Continue); err != nil {
				_, _ = c.ExecContext(context.WithoutCancel(ctx), "COMMIT")
				return err
			}
			continue
		}
		if x.res.Done++; x.res.Done%500 == 0 {
			if _, err := c.ExecContext(ctx, "COMMIT"); err != nil {
				return err
			}
		}
		progress(x.res.Done)
	}
	_, err = c.ExecContext(ctx, "COMMIT")
	return err
}

// ---------- PostgreSQL ----------

// расширения, которые дают доступ к файлам, другим серверам или неограниченному коду
var riskyExt = regexp.MustCompile(`(?i)^(plpython\w*|plperlu|pltclu|plsh|file_fdw|dblink|postgres_fdw|adminpack|pg_read_\w*|pageinspect)$`)

func (m *Manager) importPG(ctx context.Context, o ImportSQL, d *dump, x *importer, progress func(int64)) error {
	rows, err := m.strs(ctx, Postgres, o.DB, "SELECT r.rolname, r.rolsuper::text FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE d.datname = $1", o.DB)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("такой базы нет")
	}
	owner, super := rows[0][0], strings.HasPrefix(rows[0][1], "t")
	cfg, err := m.pgConfig(o.DB)
	if err != nil {
		return err
	}
	cc := cfg.ConnConfig.Config.Copy()
	cc.BuildContextWatcherHandler = cfg.ConnConfig.BuildContextWatcherHandler
	c, err := pgconn.ConnectConfig(ctx, cc)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Close(ctx)
	}()
	run := func(q string) error { _, err := c.Exec(ctx, q).ReadAll(); return err }
	auth := "SET SESSION AUTHORIZATION " + Quote(Postgres, owner)
	if m.Remote != nil && owner == m.Remote.User {
		// уже он
	} else if !super {
		if err := run(auth); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(x.out, "Владелец базы — %s, у него полные права на сервер.\n", owner)
	}
	one := !o.Continue
	if one {
		if err := run("BEGIN"); err != nil {
			return err
		}
	}
	for {
		st, meta, err := d.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if meta != "" {
			if strings.HasPrefix(meta, `\restrict`) || strings.HasPrefix(meta, `\unrestrict`) {
				continue // свежий pg_dump сам запрещает команды psql
			}
			if strings.HasPrefix(meta, `\connect`) || strings.HasPrefix(meta, `\c `) {
				if x.res.Done > 20 {
					return fmt.Errorf("строка %d: дамп переходит к другой базе. Загрузите дамп одной базы", st.Line)
				}
				x.skipped("переход к базе (\\connect)")
				continue
			}
			return fmt.Errorf("строка %d: команда psql «%s» не выполняется", st.Line, clip(meta, 80))
		}
		h := st.Head()
		w := []string{h, st.word(1), st.word(2), st.word(3)}
		long := len(st.Text) >= 1<<16
		super1 := false
		switch {
		case h == "COPY":
			if l := Split(Postgres, st.Text); len(l) != 1 || !l[0].has("STDIN") || l[0].has("PROGRAM") { // у длинной команды разобрано только начало
				return fmt.Errorf("строка %d: COPY работает только с данными из самого файла", st.Line)
			}
			src := &copyData{d: d}
			_, err := c.CopyFrom(ctx, src, st.Text)
			if !src.done {
				if _, e := io.Copy(io.Discard, src); e != nil && err == nil {
					err = e
				}
			}
			if err != nil {
				if ctx.Err() != nil || c.IsClosed() {
					return err
				}
				if err := x.failed(st.Line, err, &st, o.Continue); err != nil {
					return err
				}
				continue
			}
			x.res.Done++
			progress(x.res.Done)
			continue
		case (h == "SET" || h == "RESET") && (w[1] == "ROLE" || w[2] == "ROLE" || w[1] == "SESSION" && w[2] == "AUTHORIZATION" || w[2] == "SESSION" && w[3] == "AUTHORIZATION"):
			x.skipped("смена роли")
			continue
		case h == "GRANT", h == "REVOKE", h == "ALTER" && w[1] == "DEFAULT" && w[2] == "PRIVILEGES", h == "ALTER" && !long && st.has("OWNER"), (h == "CREATE" || h == "ALTER" || h == "DROP") && (w[1] == "ROLE" || w[1] == "USER" && w[2] != "MAPPING"):
			x.skipped("владельцы и права: объекты получает владелец базы %s", owner)
			continue
		case (h == "CREATE" || h == "ALTER" || h == "DROP") && w[1] == "DATABASE":
			x.skipped("создание и удаление баз")
			continue
		case h == "COMMENT" && w[1] == "ON" && w[2] == "EXTENSION", h == "SECURITY" && w[1] == "LABEL":
			continue
		case one && (h == "BEGIN" || h == "COMMIT" || h == "END" || h == "START" && w[1] == "TRANSACTION"):
			continue
		case h == "CREATE" && w[1] == "EXTENSION" && !super:
			i := 2
			if w[2] == "IF" {
				i = 5
			}
			name := unquoteIdent(st.tok(i))
			if riskyExt.MatchString(name) {
				if err := x.failed(st.Line, fmt.Errorf("расширение %s даёт доступ к серверу: подключите его сами в «Операциях» базы", name), &st, o.Continue); err != nil {
					return err
				}
				continue
			}
			super1 = true
		}
		soft := h == "SET" || h == "SELECT" && !long && strings.Contains(st.Text, "set_config")
		if one && soft {
			if err := run("SAVEPOINT gsp"); err != nil {
				return err
			}
		}
		if super1 {
			if err := run("RESET SESSION AUTHORIZATION"); err != nil {
				return err
			}
		}
		rr := c.ExecParams(ctx, st.Text, nil, nil, nil, nil) // одна команда: ничего лишнего в неё не поместится
		_, err = rr.Close()
		if err != nil {
			if ctx.Err() != nil || c.IsClosed() {
				return err
			}
			if soft { // настройка другой версии сервера
				if one {
					if err := run("ROLLBACK TO gsp"); err != nil {
						return err
					}
				}
				x.skipped("%s", clip(st.Text, 80))
				continue
			}
			if err := x.failed(st.Line, err, &st, o.Continue); err != nil {
				return err
			}
			if super1 {
				_ = run(auth)
			}
			continue
		}
		if super1 {
			if err := run(auth); err != nil {
				return err
			}
		}
		x.res.Done++
		progress(x.res.Done)
	}
	if one {
		return run("COMMIT")
	}
	return nil
}
