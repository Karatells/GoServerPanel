package dbx

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Состояние сервера: счётчики, подключения, переменные, медленные запросы, размеры.

// Status — снимок счётчиков; скорости считает страница по двум снимкам.
type Status struct {
	Version  string  `json:"version"`
	Uptime   int64   `json:"uptime"`
	Conns    int64   `json:"conns"`
	Active   int64   `json:"active"`
	MaxConns int64   `json:"max_conns"`
	Peak     int64   `json:"peak,omitempty"`
	Queries  int64   `json:"queries"` // MySQL — запросы, PostgreSQL — транзакции
	Hits     int64   `json:"hits"`    // чтения из памяти
	Reads    int64   `json:"reads"`   // чтения с диска
	Cache    int64   `json:"cache"`   // размер кеша, байт
	Slow     int64   `json:"slow"`
	TmpDisk  int64   `json:"tmp_disk"` // временных таблиц или файлов на диске
	Waits    int64   `json:"waits"`    // ждут блокировку сейчас
	Dead     int64   `json:"deadlocks"`
	At       float64 `json:"at"` // время снимка, с
}

func (m *Manager) Status(ctx context.Context, engine string) (*Status, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	s := &Status{At: float64(time.Now().UnixMilli()) / 1000}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", `SELECT current_setting('server_version'), extract(epoch FROM now() - pg_postmaster_start_time())::bigint,
(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'), (SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND state = 'active'), current_setting('max_connections'),
sum(xact_commit + xact_rollback)::bigint, sum(blks_hit)::bigint, sum(blks_read)::bigint, pg_size_bytes(current_setting('shared_buffers')), sum(temp_files)::bigint, sum(deadlocks)::bigint,
(SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock') FROM pg_stat_database`)
		if err != nil {
			return nil, err
		}
		r := l[0]
		s.Version = "PostgreSQL " + r[0]
		for i, p := range []*int64{&s.Uptime, &s.Conns, &s.Active, &s.MaxConns, &s.Queries, &s.Hits, &s.Reads, &s.Cache, &s.TmpDisk, &s.Dead, &s.Waits} {
			*p = atoi(r[i+1])
		}
		return s, nil
	}
	l, err := m.strs(ctx, engine, "", "SHOW GLOBAL STATUS")
	if err != nil {
		return nil, err
	}
	v := map[string]int64{}
	for _, r := range l {
		v[r[0]] = atoi(r[1])
	}
	g, err := m.strs(ctx, engine, "", "SELECT VERSION(), @@max_connections, @@innodb_buffer_pool_size")
	if err != nil {
		return nil, err
	}
	s.Version = g[0][0]
	if !strings.Contains(s.Version, "Maria") {
		s.Version = "MySQL " + s.Version
	}
	s.MaxConns, s.Cache = atoi(g[0][1]), atoi(g[0][2])
	s.Uptime, s.Conns, s.Active, s.Peak, s.Queries = v["Uptime"], v["Threads_connected"], v["Threads_running"], v["Max_used_connections"], v["Questions"]
	s.Reads = v["Innodb_buffer_pool_reads"]
	s.Hits = max(0, v["Innodb_buffer_pool_read_requests"]-s.Reads)
	s.Slow, s.TmpDisk, s.Waits, s.Dead = v["Slow_queries"], v["Created_tmp_disk_tables"], v["Innodb_row_lock_current_waits"], v["Innodb_deadlocks"]
	return s, nil
}

// Process — подключение к серверу.
type Process struct {
	ID      int64   `json:"id"`
	User    string  `json:"user"`
	Host    string  `json:"host"`
	DB      string  `json:"db"`
	State   string  `json:"state"`
	Active  bool    `json:"active"`
	Seconds int64   `json:"seconds"` // сколько длится нынешнее состояние
	Tx      int64   `json:"tx"`      // сколько открыта транзакция, -1 — не открыта
	Query   string  `json:"query"`
	By      []int64 `json:"by,omitempty"` // кто его задерживает
	Panel   bool    `json:"panel,omitempty"`
}

func (m *Manager) Processes(ctx context.Context, engine string) ([]Process, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	out := []Process{}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", `SELECT pid, COALESCE(usename, ''), COALESCE(host(client_addr), 'сокет'), COALESCE(datname, ''), COALESCE(state, backend_type), (state = 'active')::text, COALESCE(extract(epoch FROM now() - COALESCE(CASE WHEN state = 'active' THEN query_start ELSE state_change END, backend_start))::bigint, 0),
COALESCE(extract(epoch FROM now() - xact_start)::bigint, -1), left(query, 4000), array_to_string(CASE WHEN wait_event_type = 'Lock' THEN pg_blocking_pids(pid) END, ','), (application_name LIKE 'GoServerPanel%' OR pid = pg_backend_pid())::text FROM pg_stat_activity WHERE backend_type = 'client backend' ORDER BY state = 'active' DESC, 7 DESC`)
		if err != nil {
			return nil, err
		}
		states := map[string]string{"active": "выполняет запрос", "idle": "простаивает", "idle in transaction": "простаивает в транзакции", "idle in transaction (aborted)": "транзакция с ошибкой"}
		for _, r := range l {
			p := Process{ID: atoi(r[0]), User: r[1], Host: r[2], DB: r[3], State: strOr(states[r[4]], r[4]), Active: r[5] == "true", Seconds: max(0, atoi(r[6])), Tx: atoi(r[7]), Query: r[8], Panel: r[10] == "true"}
			for _, x := range comma(r[9]) {
				p.By = append(p.By, atoi(x))
			}
			out = append(out, p)
		}
		return out, nil
	}
	l, err := m.strs(ctx, engine, "", `SELECT p.ID, p.USER, p.HOST, COALESCE(p.DB, ''), p.COMMAND, COALESCE(p.STATE, ''), p.TIME, COALESCE(TIMESTAMPDIFF(SECOND, t.trx_started, NOW()), -1), COALESCE(LEFT(p.INFO, 4000), ''), p.ID = CONNECTION_ID()
FROM information_schema.PROCESSLIST p LEFT JOIN information_schema.INNODB_TRX t ON t.trx_mysql_thread_id = p.ID WHERE p.COMMAND NOT IN ('Daemon', 'Binlog Dump') ORDER BY p.COMMAND = 'Sleep', p.TIME DESC`)
	if err != nil {
		return nil, err
	}
	by := map[int64][]int64{}
	if w, err := m.strs(ctx, engine, "", "SELECT DISTINCT waiting_pid, blocking_pid FROM sys.innodb_lock_waits"); err == nil { // схемы sys может не быть
		for _, r := range w {
			by[atoi(r[0])] = append(by[atoi(r[0])], atoi(r[1]))
		}
	}
	for _, r := range l {
		p := Process{ID: atoi(r[0]), User: r[1], Host: r[2], DB: r[3], State: strOr(r[5], r[4]), Active: r[4] != "Sleep", Seconds: max(0, atoi(r[6])), Tx: atoi(r[7]), Query: r[8], By: by[atoi(r[0])], Panel: r[9] == "1"}
		if !p.Active {
			p.State = "простаивает"
			if p.Tx >= 0 {
				p.State = "простаивает в транзакции"
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// Kill останавливает запрос или закрывает подключение.
func (m *Manager) Kill(ctx context.Context, engine string, id int64, conn bool) error {
	if err := m.checkEngine(engine); err != nil {
		return err
	}
	if engine == Postgres {
		fn := map[bool]string{true: "pg_terminate_backend", false: "pg_cancel_backend"}[conn]
		l, err := m.strs(ctx, engine, "postgres", "SELECT "+fn+"(pid)::text FROM pg_stat_activity WHERE pid = $1::int AND backend_type = 'client backend'", strconv.FormatInt(id, 10))
		if err == nil && len(l) == 0 {
			err = errors.New("такого подключения уже нет")
		}
		return err
	}
	_, kill, err := m.mysqlPool()
	if err != nil {
		return err
	}
	_, err = kill.ExecContext(ctx, map[bool]string{true: "KILL ", false: "KILL QUERY "}[conn]+strconv.FormatInt(id, 10))
	return err
}

// ---------- переменные ----------

type Variable struct {
	Name    string   `json:"name"`
	Value   string   `json:"value"`
	Default string   `json:"default"`
	Text    string   `json:"text"` // описание от сервера
	Type    string   `json:"type"` // bool, int, float, enum, string
	Unit    string   `json:"unit,omitempty"`
	Min     string   `json:"min,omitempty"`
	Max     string   `json:"max,omitempty"`
	Options []string `json:"options,omitempty"`
	Restart bool     `json:"restart"` // меняется только перезапуском
	Fixed   bool     `json:"fixed"`   // не меняется вовсе
	Panel   bool     `json:"panel"`   // задана панелью
	Pending bool     `json:"pending"` // записано, но ждёт перезапуска
	Source  string   `json:"source,omitempty"`
}

var varRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,100}$`)

func (m *Manager) Variables(ctx context.Context, engine string) ([]Variable, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	out := []Variable{}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", "SELECT name, COALESCE(setting, ''), COALESCE(boot_val, ''), short_desc || COALESCE(' ' || extra_desc, ''), vartype, COALESCE(unit, ''), COALESCE(min_val, ''), COALESCE(max_val, ''), array_to_string(enumvals, E'\\x01'), context, pending_restart::text, COALESCE(sourcefile, '') FROM pg_settings ORDER BY lower(name)")
		if err != nil {
			return nil, err
		}
		for _, r := range l {
			v := Variable{Name: r[0], Value: r[1], Default: r[2], Text: r[3], Type: map[string]string{"integer": "int", "real": "float"}[r[4]], Unit: r[5], Min: r[6], Max: r[7], Restart: r[9] == "postmaster", Fixed: r[9] == "internal", Pending: r[10] == "true", Panel: strings.HasSuffix(r[11], "postgresql.auto.conf")}
			if v.Type == "" {
				v.Type = r[4]
			}
			if r[8] != "" {
				v.Options = strings.Split(r[8], "\x01")
			}
			out = append(out, v)
		}
		return out, nil
	}
	mine, err := m.readPanelConf(ctx)
	if err != nil {
		mine = nil
	}
	l, err := m.strs(ctx, engine, "", "SELECT VARIABLE_NAME, COALESCE(GLOBAL_VALUE, ''), COALESCE(DEFAULT_VALUE, ''), VARIABLE_COMMENT, VARIABLE_TYPE, COALESCE(NUMERIC_MIN_VALUE, ''), COALESCE(NUMERIC_MAX_VALUE, ''), COALESCE(ENUM_VALUE_LIST, ''), READ_ONLY FROM information_schema.SYSTEM_VARIABLES WHERE VARIABLE_SCOPE <> 'SESSION ONLY' ORDER BY 1")
	if err == nil {
		for _, r := range l {
			v := Variable{Name: strings.ToLower(r[0]), Value: r[1], Default: r[2], Text: r[3], Min: r[5], Max: r[6], Restart: r[8] == "YES"}
			switch t := r[4]; {
			case t == "BOOLEAN":
				v.Type, v.Options = "bool", nil
			case strings.Contains(t, "INT"):
				v.Type = "int"
			case t == "DOUBLE":
				v.Type = "float"
			case t == "ENUM":
				v.Type, v.Options = "enum", strings.Split(r[7], ",")
			default:
				v.Type = "string"
			}
			_, v.Panel = mine[v.Name]
			out = append(out, v)
		}
		return out, nil
	}
	l, err = m.strs(ctx, engine, "", "SHOW GLOBAL VARIABLES")
	if err != nil {
		return nil, err
	}
	src := map[string][]string{}
	if i, err := m.strs(ctx, engine, "", "SELECT VARIABLE_NAME, VARIABLE_SOURCE, COALESCE(MIN_VALUE, ''), COALESCE(MAX_VALUE, '') FROM performance_schema.variables_info"); err == nil {
		for _, r := range i {
			src[r[0]] = r
		}
	}
	for _, r := range l {
		v := Variable{Name: r[0], Value: r[1], Type: "string"}
		if i := src[r[0]]; i != nil {
			v.Source = strings.ToLower(i[1])
			if i[3] != "0" {
				v.Min, v.Max = i[2], i[3]
			}
		}
		if _, err := strconv.ParseInt(r[1], 10, 64); err == nil {
			v.Type = "int"
		} else if r[1] == "ON" || r[1] == "OFF" {
			v.Type = "bool"
		}
		_, v.Panel = mine[v.Name]
		out = append(out, v)
	}
	return out, nil
}

// pgLists — переменные-списки: каждый элемент берётся в кавычки отдельно.
var pgLists = []string{"search_path", "shared_preload_libraries", "session_preload_libraries", "local_preload_libraries", "temp_tablespaces", "unix_socket_directories"}

// SetVariable меняет переменную. restart — новое значение подействует после перезапуска.
// value == nil возвращает исходное. MySQL: keep — записать в файл панели.
func (m *Manager) SetVariable(ctx context.Context, engine, name string, value *string, keep bool) (restart bool, err error) {
	if err := m.checkEngine(engine); err != nil {
		return false, err
	}
	if !varRe.MatchString(name) {
		return false, errors.New("некорректное имя переменной")
	}
	if value != nil && (len(*value) > 2000 || strings.ContainsAny(*value, "\r\n\x00")) {
		return false, errors.New("некорректное значение")
	}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", "SELECT context FROM pg_settings WHERE name = $1", name)
		if err != nil {
			return false, err
		}
		if len(l) == 0 || l[0][0] == "internal" {
			return false, errors.New("эту переменную изменить нельзя")
		}
		q := "ALTER SYSTEM RESET " + pgVar(name)
		if value != nil {
			v := Literal(engine, *value)
			if slices.Contains(pgLists, name) {
				var p []string
				for _, x := range strings.Split(*value, ",") {
					p = append(p, Literal(engine, strings.TrimSpace(x)))
				}
				v = strings.Join(p, ", ")
			}
			q = "ALTER SYSTEM SET " + pgVar(name) + " = " + v
		}
		if err := m.alterSystem(ctx, q); err != nil {
			return false, err
		}
		if _, err := m.strs(ctx, engine, "postgres", "SELECT pg_reload_conf()::text"); err != nil {
			return false, err
		}
		return l[0][0] == "postmaster", nil
	}
	if keep || name == "slow_query_log_file" {
		if err := m.checkRemote(); err != nil {
			return false, err
		}
	}
	v := "DEFAULT"
	if value != nil {
		if v = Literal(engine, *value); numRe.MatchString(*value) {
			v = *value
		}
	}
	if name == "slow_query_log_file" && value != nil && filepath.Dir(*value) == slowDir {
		if err := m.makeSlowDir(ctx); err != nil {
			return false, err
		}
	}
	pool, _, err := m.mysqlPool()
	if err != nil {
		return false, err
	}
	if _, err := pool.ExecContext(ctx, "SET GLOBAL "+Quote(engine, name)+" = "+v); err != nil {
		if n := myErr(err); n != 1238 { // только для чтения
			return false, err
		}
		if !keep {
			return false, errors.New("эта переменная меняется только через файл настроек и перезапуск")
		}
		restart = true
	}
	if keep {
		return restart, m.writePanelConf(ctx, name, value)
	}
	return false, nil
}

func pgVar(n string) string {
	p := strings.Split(n, ".")
	for i := range p {
		p[i] = Quote(Postgres, p[i])
	}
	return strings.Join(p, ".")
}

// alterSystem выполняется вне транзакции: внутри неё PostgreSQL эту команду не принимает.
func (m *Manager) alterSystem(ctx context.Context, q string) error {
	p, err := m.pgPool("postgres")
	if err != nil {
		return err
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	_, err = c.Conn().PgConn().Exec(ctx, q).ReadAll()
	return err
}

const panelConf = "zz-goserverpanel.cnf"

// ConfFile — файл, куда панель пишет постоянные настройки сервера.
func (m *Manager) ConfFile(ctx context.Context, engine string) (string, error) {
	if err := m.checkRemote(); err != nil {
		return "", err
	}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", "SELECT current_setting('data_directory')")
		if err != nil {
			return "", err
		}
		return filepath.Join(l[0][0], "postgresql.auto.conf"), nil
	}
	l, err := m.strs(ctx, engine, "", "SELECT VERSION()")
	if err != nil {
		return "", err
	}
	dirs := []string{"/etc/mysql/mysql.conf.d", "/etc/mysql/conf.d", "/etc/my.cnf.d"}
	if strings.Contains(l[0][0], "Maria") {
		dirs = []string{"/etc/mysql/mariadb.conf.d", "/etc/mysql/conf.d", "/etc/my.cnf.d"}
	}
	if m.MySQLConfDir != "" {
		dirs = []string{m.MySQLConfDir}
	}
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return filepath.Join(d, panelConf), nil
		}
	}
	return "", errors.New("не найден каталог настроек MySQL")
}

func (m *Manager) readPanelConf(ctx context.Context) (map[string]string, error) {
	p, err := m.ConfFile(ctx, MySQL)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out, nil
}

func (m *Manager) writePanelConf(ctx context.Context, name string, value *string) error {
	p, err := m.ConfFile(ctx, MySQL)
	if err != nil {
		return err
	}
	all, err := m.readPanelConf(ctx)
	if err != nil {
		return err
	}
	if delete(all, name); value != nil {
		v := *value
		if strings.ContainsAny(v, " #;'\"\\") || v == "" {
			v = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
		}
		all[name] = v
	}
	var l []string
	for k, v := range all {
		l = append(l, k+" = "+v+"\n")
	}
	sort.Strings(l)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte("# Файл ведёт GoServerPanel: «Базы → Сервер → Переменные».\n[mysqld]\n"+strings.Join(l, "")), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Unit — служба systemd этого сервера.
func (m *Manager) Unit(ctx context.Context, engine string) (string, error) {
	if err := m.checkRemote(); err != nil {
		return "", err
	}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", "SELECT current_setting('config_file')")
		if err != nil {
			return "", err
		}
		if p := strings.Split(l[0][0], "/"); len(p) == 6 && p[1] == "etc" && p[2] == "postgresql" { // Debian: /etc/postgresql/16/main/postgresql.conf
			return "postgresql@" + p[3] + "-" + p[4], nil
		}
		return "postgresql", nil
	}
	l, err := m.strs(ctx, engine, "", "SELECT VERSION()")
	if err != nil {
		return "", err
	}
	if strings.Contains(l[0][0], "Maria") {
		return "mariadb", nil
	}
	return "mysql", nil
}

// Alive ждёт, пока сервер начнёт отвечать.
func (m *Manager) Alive(ctx context.Context, engine string, wait time.Duration) error {
	end := time.Now().Add(wait)
	for {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := m.strs(c, engine, "postgres", "SELECT 1")
		cancel()
		if err == nil || time.Now().After(end) || ctx.Err() != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---------- медленные запросы ----------

type SlowQuery struct {
	Query  string    `json:"query"` // значения заменены на ?
	Sample string    `json:"sample,omitempty"`
	DB     string    `json:"db"`
	User   string    `json:"user"`
	Count  int64     `json:"count"`
	Total  float64   `json:"total"` // с
	Max    float64   `json:"max"`
	Rows   int64     `json:"rows"`           // прочитано или возвращено
	Last   time.Time `json:"last,omitempty"` // последний раз
}

type SlowReport struct {
	On      bool        `json:"on"`
	Limit   string      `json:"limit,omitempty"` // порог, с
	File    string      `json:"file,omitempty"`
	Suggest string      `json:"suggest,omitempty"` // куда лучше писать журнал: там его чистит ротация
	Part    bool        `json:"part,omitempty"`    // прочитан только конец журнала
	Need    string      `json:"need,omitempty"`    // PostgreSQL: чего не хватает: preload, extension
	Since   string      `json:"since,omitempty"`
	Rows    string      `json:"rows"` // что означает Rows
	Top     []SlowQuery `json:"top"`
	Notice  string      `json:"notice,omitempty"`
}

// slowDir — каталог журналов из пакетов Debian и Ubuntu: его чистит logrotate. Журнал в каталоге данных рос бы без конца.
var slowDir = "/var/log/mysql"

func rotated() bool {
	for _, n := range []string{"mariadb", "mysql-server", "mysql-server-8.0"} {
		if b, err := os.ReadFile("/etc/logrotate.d/" + n); err == nil && strings.Contains(string(b), slowDir+"/*") {
			return true
		}
	}
	return false
}

// makeSlowDir создаёт каталог журналов, если пакет его не создал: владелец тот же, что у каталога данных.
func (m *Manager) makeSlowDir(ctx context.Context) error {
	l, err := m.strs(ctx, MySQL, "", "SELECT @@datadir")
	if err != nil {
		return err
	}
	st, err := os.Stat(l[0][0])
	if err != nil {
		return err
	}
	if err := os.Mkdir(slowDir, 0o750); err != nil {
		if os.IsExist(err) {
			return nil
		}
		return err
	}
	if t, ok := st.Sys().(*syscall.Stat_t); ok {
		return os.Chown(slowDir, int(t.Uid), int(t.Gid))
	}
	return nil
}

const slowTail = 16 << 20

func (m *Manager) Slow(ctx context.Context, engine string) (*SlowReport, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	out := &SlowReport{Top: []SlowQuery{}, Rows: "прочитано строк"}
	if engine == Postgres {
		out.Rows = "возвращено строк"
		l, err := m.strs(ctx, engine, "postgres", "SELECT (current_setting('shared_preload_libraries') LIKE '%pg_stat_statements%')::text, (SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'), current_setting('server_version_num')")
		if err != nil {
			return nil, err
		}
		if l[0][0] != "true" {
			out.Need = "preload"
			return out, nil
		}
		if l[0][1] == "0" {
			out.Need = "extension"
			return out, nil
		}
		out.On = true
		t, mx := "total_exec_time", "max_exec_time"
		if atoi(l[0][2]) < 130000 {
			t, mx = "total_time", "max_time"
		}
		l, err = m.strs(ctx, engine, "postgres", "SELECT left(s.query, 4000), COALESCE(d.datname, ''), COALESCE(pg_get_userbyid(s.userid), ''), s.calls, s."+t+" / 1000, s."+mx+" / 1000, s.rows FROM pg_stat_statements s LEFT JOIN pg_database d ON d.oid = s.dbid ORDER BY s."+t+" DESC LIMIT 100")
		if err != nil {
			return nil, err
		}
		for _, r := range l {
			tot, _ := strconv.ParseFloat(r[4], 64)
			mxv, _ := strconv.ParseFloat(r[5], 64)
			out.Top = append(out.Top, SlowQuery{Query: r[0], DB: r[1], User: r[2], Count: atoi(r[3]), Total: tot, Max: mxv, Rows: atoi(r[6])})
		}
		return out, nil
	}
	l, err := m.strs(ctx, engine, "", "SELECT @@global.slow_query_log, @@global.long_query_time, @@global.slow_query_log_file, @@datadir, @@global.log_output")
	if err != nil {
		return nil, err
	}
	r := l[0]
	out.On, out.Limit = r[0] == "1", strings.TrimSuffix(strings.TrimRight(r[1], "0"), ".")
	if out.File = r[2]; !filepath.IsAbs(out.File) {
		out.File = filepath.Join(r[3], out.File)
	}
	if m.Remote != nil {
		out.Notice = "Журнал лежит на удалённом сервере, панель его не читает."
		return out, nil
	}
	if filepath.Dir(out.File) != slowDir && rotated() {
		out.Suggest = slowDir + map[bool]string{true: "/mariadb-slow.log", false: "/mysql-slow.log"}[m.maria(ctx)]
	}
	if !strings.Contains(r[4], "FILE") {
		out.Notice = "Журнал пишется не в файл (log_output = " + r[4] + "): панель его не читает."
		return out, nil
	}
	f, err := os.Open(out.File)
	if err != nil {
		if !os.IsNotExist(err) {
			out.Notice = err.Error()
		}
		return out, nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return out, err
	}
	if st.Size() > slowTail {
		out.Part = true
		if _, err := f.Seek(-slowTail, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	out.Top = parseSlow(f)
	return out, nil
}

var (
	slowUser = regexp.MustCompile(`^# User@Host: (\S*?)\[`)
	slowTime = regexp.MustCompile(`Query_time: ([\d.]+).*Rows_examined: (\d+)`)
	slowBase = regexp.MustCompile(`Schema: (\S+)`)
	normStr  = regexp.MustCompile(`'(?:[^'\\]|\\.|'')*'|"(?:[^"\\]|\\.|"")*"|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b`)
	normList = regexp.MustCompile(`\(\s*\?(?:\s*,\s*\?)+\s*\)`)
	normRows = regexp.MustCompile(`(\(\?\))(?:\s*,\s*\(\?\))+`)
	normGap  = regexp.MustCompile(`\s+`)
)

// normalize убирает значения: одинаковые запросы с разными данными считаются одним.
func normalize(q string) string {
	q = normGap.ReplaceAllString(strings.TrimSpace(q), " ")
	q = normStr.ReplaceAllString(q, "?")
	q = normList.ReplaceAllString(q, "(?)")
	return clip(normRows.ReplaceAllString(q, "$1"), 4000)
}

func parseSlow(r io.Reader) []SlowQuery {
	by := map[string]*SlowQuery{}
	var cur *SlowQuery
	var text strings.Builder
	flush := func() {
		if cur == nil {
			return
		}
		q := strings.TrimSuffix(strings.TrimSpace(text.String()), ";")
		text.Reset()
		if q == "" {
			return
		}
		n := normalize(q)
		k := cur.DB + "\x00" + n
		s := by[k]
		if s == nil {
			if len(by) >= 5000 {
				return
			}
			s = &SlowQuery{Query: n, DB: cur.DB}
			by[k] = s
		}
		s.Count++
		s.Total += cur.Total
		if cur.Total >= s.Max {
			s.Max, s.Sample = cur.Total, clip(q, 8000)
		}
		s.Rows, s.User = s.Rows+cur.Rows, cur.User
		if cur.Last.After(s.Last) {
			s.Last = cur.Last
		}
	}
	db := ""
	head := false
	sc := bufio.NewReaderSize(r, 1<<16)
	for {
		l, err := sc.ReadString('\n')
		t := strings.TrimRight(l, "\r\n")
		switch {
		case strings.HasPrefix(t, "# "):
			if !head {
				flush()
				cur, head = &SlowQuery{DB: db}, true
			}
			if m := slowUser.FindStringSubmatch(t); m != nil {
				cur.User = m[1]
			}
			if m := slowBase.FindStringSubmatch(t); m != nil && !strings.HasSuffix(m[1], ":") {
				cur.DB = m[1]
			}
			if m := slowTime.FindStringSubmatch(t); m != nil {
				cur.Total, _ = strconv.ParseFloat(m[1], 64)
				cur.Rows = atoi(m[2])
			}
		case cur == nil: // обрывок записи или заголовок журнала
		default:
			head = false
			low := strings.ToLower(t)
			if n, ok := strings.CutPrefix(low, "set timestamp="); ok && text.Len() == 0 {
				cur.Last = time.Unix(atoi(strings.TrimSuffix(n, ";")), 0)
			} else if strings.HasPrefix(low, "use ") && text.Len() == 0 {
				db = strings.Trim(strings.TrimSuffix(t[4:], ";"), "`")
				cur.DB = db
			} else if text.Len() < 1<<20 {
				text.WriteString(l)
			}
		}
		if err != nil {
			break
		}
	}
	flush()
	out := make([]SlowQuery, 0, len(by))
	for _, s := range by {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Total > out[j].Total })
	return out[:min(len(out), 100)]
}

// SlowReset начинает статистику заново. В MySQL журнал — файл: его очищает служба ротации.
func (m *Manager) SlowReset(ctx context.Context, engine string) error {
	if engine != Postgres {
		return errors.New("журнал медленных запросов очищает logrotate")
	}
	_, err := m.strs(ctx, engine, "postgres", "SELECT pg_stat_statements_reset()::text")
	return err
}

// StatExtension создаёт расширение статистики запросов.
func (m *Manager) StatExtension(ctx context.Context) error {
	return m.write(ctx, Postgres, "postgres", func(e execFn) error {
		_, err := e("CREATE EXTENSION IF NOT EXISTS pg_stat_statements", nil)
		return err
	})
}

// ---------- размеры и индексы ----------

type SizeRow struct {
	Ref
	Index string `json:"index,omitempty"`
	Size  int64  `json:"size"`
	Rows  int64  `json:"rows"`
}

type SizeReport struct {
	Big    []SizeRow `json:"big"`    // самые большие таблицы
	Unused []SizeRow `json:"unused"` // индексы, которыми не пользовались
	Since  string    `json:"since,omitempty"`
	Note   string    `json:"note,omitempty"`
}

func (m *Manager) Sizes(ctx context.Context, engine string) (*SizeReport, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	out := &SizeReport{Big: []SizeRow{}, Unused: []SizeRow{}}
	if engine == MySQL {
		l, err := m.strs(ctx, engine, "", "SELECT TABLE_SCHEMA, TABLE_NAME, COALESCE(DATA_LENGTH + INDEX_LENGTH, 0), COALESCE(TABLE_ROWS, 0) FROM information_schema.TABLES WHERE TABLE_TYPE = 'BASE TABLE' AND TABLE_SCHEMA NOT IN ('mysql','sys','information_schema','performance_schema') ORDER BY 3 DESC LIMIT 30")
		if err != nil {
			return nil, err
		}
		for _, r := range l {
			out.Big = append(out.Big, SizeRow{Ref: Ref{DB: r[0], Name: r[1]}, Size: atoi(r[2]), Rows: atoi(r[3])})
		}
		ps, err := m.strs(ctx, engine, "", "SELECT @@performance_schema, VARIABLE_VALUE FROM "+map[bool]string{true: "information_schema.GLOBAL_STATUS", false: "performance_schema.global_status"}[m.maria(ctx)]+" WHERE VARIABLE_NAME = 'UPTIME'")
		if err != nil || len(ps) == 0 || ps[0][0] != "1" {
			out.Note = "Сервер не считает обращения к индексам: переменная performance_schema выключена."
			return out, nil
		}
		out.Since = time.Now().Add(-time.Duration(atoi(ps[0][1])) * time.Second).Format(time.RFC3339)
		l, err = m.strs(ctx, engine, "", "SELECT object_schema, object_name, index_name FROM sys.schema_unused_indexes WHERE object_schema NOT IN ('mysql','sys') ORDER BY 1, 2, 3 LIMIT 200")
		if err != nil {
			out.Note = ErrText(err)
			return out, nil
		}
		for _, r := range l {
			out.Unused = append(out.Unused, SizeRow{Ref: Ref{DB: r[0], Name: r[1]}, Index: r[2]})
		}
		return out, nil
	}
	dbs, err := m.Databases(ctx, engine)
	if err != nil {
		return nil, err
	}
	for _, d := range dbs {
		if d.System {
			continue
		}
		l, err := m.strs(ctx, engine, d.Name, `(SELECT 't', n.nspname, c.relname, '', pg_total_relation_size(c.oid), GREATEST(c.reltuples, 0)::bigint FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','m') AND n.nspname NOT IN ('pg_catalog','information_schema') ORDER BY 5 DESC LIMIT 30)
UNION ALL (SELECT 'i', s.schemaname, s.relname, s.indexrelname, pg_relation_size(s.indexrelid), 0 FROM pg_stat_user_indexes s JOIN pg_index i ON i.indexrelid = s.indexrelid WHERE s.idx_scan = 0 AND NOT i.indisunique AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = s.indexrelid) ORDER BY 5 DESC LIMIT 100)`)
		if err != nil {
			continue // базу могли закрыть для подключений
		}
		for _, r := range l {
			x := SizeRow{Ref: Ref{DB: d.Name, Schema: r[1], Name: r[2]}, Index: r[3], Size: atoi(r[4]), Rows: atoi(r[5])}
			if r[0] == "t" {
				out.Big = append(out.Big, x)
			} else {
				out.Unused = append(out.Unused, x)
			}
		}
	}
	for _, l := range []*[]SizeRow{&out.Big, &out.Unused} {
		sort.SliceStable(*l, func(i, j int) bool { return (*l)[i].Size > (*l)[j].Size })
	}
	out.Big, out.Unused = out.Big[:min(30, len(out.Big))], out.Unused[:min(200, len(out.Unused))]
	if s, err := m.strs(ctx, engine, "postgres", "SELECT COALESCE(max(stats_reset), pg_postmaster_start_time())::text FROM pg_stat_database"); err == nil {
		out.Since = s[0][0]
	}
	return out, nil
}

func (m *Manager) maria(ctx context.Context) bool {
	l, err := m.strs(ctx, MySQL, "", "SELECT VERSION()")
	return err == nil && strings.Contains(l[0][0], "Maria")
}
