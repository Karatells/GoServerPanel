// Package dbx — редактор баз данных: MySQL/MariaDB и PostgreSQL через драйверы.
// Значения приходят от сервера текстом и так же уходят в браузер: BIGINT и DECIMAL не искажаются.
package dbx

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	MySQL    = "mysql"
	Postgres = "postgres"

	poolSize = 4
	poolIdle = time.Minute
)

// Manager держит подключения к местным серверам. Подключается при первом запросе.
type Manager struct {
	MySQLSocket string
	MySQLConf   string // файл с [client]: логин и пароль root, если вход по сокету отключён
	PGSocketDir string
	PGUser      string // роль и системный пользователь; они совпадают при входе peer
	PGOSUser    string // если отличается от PGUser (проверки)

	mu   sync.Mutex
	my   *sql.DB
	kill *sql.DB
	pg   map[string]*pgxpool.Pool
}

// Installed сообщает, есть ли сокет сервера.
func (m *Manager) Installed(engine string) bool {
	if engine == MySQL {
		_, err := os.Stat(m.mysqlConfig().Addr)
		return err == nil
	}
	_, _, err := m.pgSocket()
	return err == nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.my != nil {
		m.my.Close()
		m.kill.Close()
		m.my = nil
	}
	for _, p := range m.pg {
		go p.Close()
	}
	m.pg = nil
}

// Release закрывает подключения к базе: иначе PostgreSQL не даст её удалить.
func (m *Manager) Release(engine, db string) {
	if engine != Postgres {
		return
	}
	m.mu.Lock()
	p := m.pg[db]
	delete(m.pg, db)
	m.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// ---------- MySQL ----------

func (m *Manager) mysqlConfig() *mysql.Config {
	c := mysql.NewConfig()
	c.Net, c.Addr, c.User = "unix", m.MySQLSocket, "root"
	c.Timeout = 5 * time.Second
	c.InterpolateParams = true // текстовый протокол: значения приходят так, как их печатает сервер
	c.ClientFoundRows = true
	_ = c.Apply(mysql.Charset("utf8mb4", ""))
	// Подключения только читают. В строгом режиме MySQL 8 не позволяет даже искать по дате 0000-00-00.
	c.Params = map[string]string{"sql_mode": "''"}
	for k, v := range readClientConf(m.MySQLConf) {
		switch k {
		case "user":
			c.User = v
		case "password":
			c.Passwd = v
		case "socket":
			c.Addr = v
		}
	}
	return c
}

// readClientConf читает [client] из .my.cnf.
func readClientConf(path string) map[string]string {
	out := map[string]string{}
	if path == "" {
		return out
	}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	in := false
	for sc := bufio.NewScanner(f); sc.Scan(); {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") {
			in = l == "[client]"
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !in || !ok || strings.HasPrefix(l, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) > 1 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

func (m *Manager) mysqlPool() (*sql.DB, *sql.DB, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.my != nil {
		return m.my, m.kill, nil
	}
	cn, err := mysql.NewConnector(m.mysqlConfig())
	if err != nil {
		return nil, nil, err
	}
	m.my, m.kill = sql.OpenDB(cn), sql.OpenDB(cn)
	m.my.SetMaxOpenConns(2 * poolSize)
	m.my.SetConnMaxIdleTime(poolIdle)
	m.kill.SetMaxOpenConns(2) // отдельно: остановить запрос нужно и при занятом пуле
	m.kill.SetConnMaxIdleTime(poolIdle)
	return m.my, m.kill, nil
}

func (m *Manager) queryMySQL(ctx context.Context, q string, args []any, each func([][]byte) error) error {
	db, kill, err := m.mysqlPool()
	if err != nil {
		return err
	}
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var id int64
	if err := c.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		return err
	}
	// Драйвер при отмене только рвёт связь, и сервер продолжает считать. Останавливаем сам запрос.
	stop := context.AfterFunc(ctx, func() {
		kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = kill.ExecContext(kctx, "KILL "+strconv.FormatInt(id, 10))
	})
	defer stop()
	tx, err := c.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return ctxErr(ctx, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	raw, ptr, vals := make([]sql.RawBytes, len(cols)), make([]any, len(cols)), make([][]byte, len(cols))
	for i := range raw {
		ptr[i] = &raw[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptr...); err != nil {
			return err
		}
		for i := range raw {
			vals[i] = raw[i]
		}
		if err := each(vals); err != nil {
			return err
		}
	}
	return ctxErr(ctx, rows.Err())
}

// ctxErr: при отмене драйвер сообщает о разорванной связи, а причина — срок.
func ctxErr(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// ---------- PostgreSQL ----------

// pgSocket находит сокет сервера с наименьшим портом.
func (m *Manager) pgSocket() (path string, port uint16, err error) {
	list, _ := filepath.Glob(filepath.Join(m.PGSocketDir, ".s.PGSQL.*"))
	var ports []int
	for _, p := range list {
		if n, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(p), ".s.PGSQL.")); err == nil {
			ports = append(ports, n)
		}
	}
	if len(ports) == 0 {
		return "", 0, errors.New("сервер PostgreSQL не запущен")
	}
	sort.Ints(ports)
	return filepath.Join(m.PGSocketDir, ".s.PGSQL."+strconv.Itoa(ports[0])), uint16(ports[0]), nil
}

func (m *Manager) pgPool(db string) (*pgxpool.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pg[db]; p != nil {
		return p, nil
	}
	sock, port, err := m.pgSocket()
	if err != nil {
		return nil, err
	}
	// Строка фиксированная: имя базы подставляется в поле, а не в неё. Окружение и ~/.pgpass не влияют.
	cfg, err := pgxpool.ParseConfig("host=" + m.PGSocketDir + " sslmode=disable user=" + m.PGUser + " dbname=postgres")
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Database, cfg.ConnConfig.Port, cfg.ConnConfig.Password = db, port, ""
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams = map[string]string{"application_name": "GoServerPanel", "client_encoding": "UTF8", "bytea_output": "hex", "DateStyle": "ISO", "IntervalStyle": "postgres", "extra_float_digits": "1"}
	osUser := m.PGOSUser
	if osUser == "" {
		osUser = m.PGUser
	}
	cfg.ConnConfig.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) { return dialAs(ctx, osUser, sock) }
	// отмена останавливает запрос на сервере, а не только ожидание ответа
	cfg.ConnConfig.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: c, CancelRequestDelay: 0, DeadlineDelay: 5 * time.Second}
	}
	cfg.MaxConns, cfg.MinConns, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod = poolSize, 0, poolIdle, poolIdle/2
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, err
	}
	if m.pg == nil {
		m.pg = map[string]*pgxpool.Pool{}
	}
	m.pg[db] = p
	return p, nil
}

func (m *Manager) queryPG(ctx context.Context, db, q string, args []any, each func([][]byte) error) error {
	if db == "" {
		db = "postgres"
	}
	p, err := m.pgPool(db)
	if err != nil {
		return err
	}
	pc, err := p.Acquire(ctx)
	if err != nil {
		return ctxErr(ctx, err)
	}
	defer pc.Release()
	c := pc.Conn().PgConn()
	if _, err := c.Exec(ctx, "BEGIN READ ONLY").ReadAll(); err != nil {
		return ctxErr(ctx, err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.Exec(rctx, "ROLLBACK").ReadAll()
	}()
	vals := make([][]byte, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case nil:
		case []byte:
			vals[i] = []byte(`\x` + hex.EncodeToString(v))
		default:
			vals[i] = []byte(fmt.Sprint(v))
		}
	}
	rr := c.ExecParams(ctx, q, vals, nil, nil, nil)
	for rr.NextRow() {
		if err := each(rr.Values()); err != nil {
			_, _ = rr.Close()
			return err
		}
	}
	_, err = rr.Close()
	return ctxErr(ctx, err)
}

// ---------- общее ----------

// query выполняет читающий запрос. Срезы в each действительны только до возврата.
func (m *Manager) query(ctx context.Context, engine, db, q string, args []any, each func([][]byte) error) error {
	switch engine {
	case MySQL:
		return m.queryMySQL(ctx, q, args, each)
	case Postgres:
		return m.queryPG(ctx, db, q, args, each)
	}
	return fmt.Errorf("неизвестная СУБД %q", engine)
}

// strs читает небольшой результат целиком; NULL становится пустой строкой.
func (m *Manager) strs(ctx context.Context, engine, db, q string, args ...any) ([][]string, error) {
	var out [][]string
	err := m.query(ctx, engine, db, q, args, func(v [][]byte) error {
		r := make([]string, len(v))
		for i := range v {
			r[i] = string(v[i])
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// ErrText делает ошибку понятной; текст сервера сохраняется.
func ErrText(err error) string {
	var my *mysql.MySQLError
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "запрос не уложился в отведённое время и остановлен"
	case errors.Is(err, context.Canceled):
		return "запрос остановлен"
	case errors.As(err, &my):
		switch my.Number {
		case 1045, 1698:
			return "сервер баз не пустил панель: root не может войти через сокет. Укажите логин и пароль в /root/.my.cnf"
		case 1049:
			return "такой базы нет"
		case 1146:
			return "такой таблицы нет"
		}
		return fmt.Sprintf("%s (ошибка %d)", my.Message, my.Number)
	case errors.As(err, &pg):
		switch pg.Code {
		case "3D000":
			return "такой базы нет"
		case "42P01":
			return "такой таблицы нет"
		case "28000", "28P01":
			return "сервер баз не пустил панель: " + pg.Message
		}
		s := pg.Message
		if pg.Detail != "" {
			s += ". " + pg.Detail
		}
		return fmt.Sprintf("%s (ошибка %s)", s, pg.Code)
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return "сервер баз не отвечает: " + op.Err.Error()
	}
	return err.Error()
}
