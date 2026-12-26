package dbx

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Сеансы SQL-редактора: у каждого своё подключение, поэтому живут временные таблицы, переменные и транзакции.

const (
	maxSessions = 10
	sessionIdle = 15 * time.Minute
	ResultRows  = 1000
	resultCell  = 16 << 10 // длиннее — только начало
	resultBytes = 16 << 20 // на один результат
	explainMax  = 8 << 20
)

// ErrNoSession — сеанс закрыт: истёк срок, перезапущена панель или оборвалась связь.
var ErrNoSession = errors.New("сеанс закрыт")

type Session struct {
	ID, Owner, Engine string

	m    *Manager
	run  sync.Mutex // одновременно выполняется один набор запросов
	used time.Time  // под Manager.mu
	busy bool       // под Manager.mu
	stop context.CancelFunc

	db       string
	readonly bool
	mydb     *sql.DB
	my       *sql.Conn
	myID     int64
	pg       *pgconn.PgConn
	notes    []string
	limit    string // действующий sql_select_limit
	quiet    bool   // следующий запрос спрашивает ROW_COUNT() или FOUND_ROWS(): не вставлять перед ним своих
	types    map[uint32]*Column
}

// OpenSession открывает подключение к базе.
func (m *Manager) OpenSession(ctx context.Context, engine, db, owner string) (*Session, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	m.expire(time.Now().Add(-sessionIdle))
	m.mu.Lock()
	n := len(m.sessions)
	m.mu.Unlock()
	if n >= maxSessions {
		return nil, fmt.Errorf("открыто уже %d сеансов: закройте лишние вкладки", n)
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	s := &Session{ID: hex.EncodeToString(b), Owner: owner, Engine: engine, m: m, db: db, used: time.Now(), types: map[uint32]*Column{}}
	if err := s.connect(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		go s.disconnect()
		return nil, ErrNoSession
	}
	if m.sessions == nil {
		m.sessions = map[string]*Session{}
	}
	m.sessions[s.ID] = s
	return s, nil
}

func (s *Session) connect(ctx context.Context) error {
	if s.Engine == Postgres {
		db := s.db
		if db == "" {
			db = "postgres"
		}
		cfg, err := s.m.pgConfig(db)
		if err != nil {
			return err
		}
		c := cfg.ConnConfig.Config.Copy()
		c.BuildContextWatcherHandler = func(p *pgconn.PgConn) ctxwatch.Handler { // остановкой запросов занимается Run
			return &pgconn.DeadlineContextWatcherHandler{Conn: p.Conn()}
		}
		c.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
			if len(s.notes) < 50 {
				s.notes = append(s.notes, n.Severity+": "+n.Message)
			}
		}
		s.pg, err = pgconn.ConnectConfig(ctx, c)
		return err
	}
	c := s.m.mysqlConfig()
	c.DBName, c.ClientFoundRows = s.db, false
	delete(c.Params, "sql_mode") // запросы пользователя идут в режиме самого сервера
	cn, err := mysql.NewConnector(c)
	if err != nil {
		return err
	}
	s.mydb = sql.OpenDB(cn)
	if s.my, err = s.mydb.Conn(ctx); err == nil {
		err = s.my.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&s.myID)
	}
	if err != nil {
		s.mydb.Close()
	}
	return err
}

// disconnect: незавершённую транзакцию сервер откатывает сам.
func (s *Session) disconnect() {
	if s.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.pg.Close(ctx)
		return
	}
	_ = s.my.Raw(func(any) error { return driver.ErrBadConn })
	_ = s.mydb.Close()
}

// SessionOf возвращает сеанс, если он принадлежит owner.
func (m *Manager) SessionOf(engine, id, owner string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil || s.Owner != owner || s.Engine != engine {
		return nil, ErrNoSession
	}
	s.used = time.Now()
	return s, nil
}

// Stop останавливает идущий запрос; сеанс остаётся.
func (m *Manager) Stop(s *Session) {
	m.mu.Lock()
	stop := s.stop
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// Verbs — команды запросов по порядку, без повторов: для журнала.
func Verbs(list []Stmt) string {
	var out []string
	seen := map[string]bool{}
	for i := range list {
		if v := list[i].verb(); !seen[v] && len(v) < 20 && len(out) < 20 {
			seen[v] = true
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
}

// CloseSession останавливает запрос и закрывает подключение; канал закрывается, когда подключения уже нет.
func (m *Manager) CloseSession(s *Session) <-chan struct{} {
	m.mu.Lock()
	delete(m.sessions, s.ID)
	stop := s.stop
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.run.Lock()
		defer s.run.Unlock()
		s.disconnect()
	}()
	return done
}

func (m *Manager) pickSessions(match func(*Session) bool) (out []*Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if match(s) {
			out = append(out, s)
		}
	}
	return out
}

// expire закрывает сеансы, которыми не пользовались с момента before.
func (m *Manager) expire(before time.Time) {
	for _, s := range m.pickSessions(func(s *Session) bool { return !s.busy && s.used.Before(before) }) {
		m.CloseSession(s)
	}
}

func (m *Manager) closeSessions() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	for _, s := range m.pickSessions(func(*Session) bool { return true }) {
		m.CloseSession(s)
	}
}

// dropSessions закрывает сеансы удаляемой базы.
func (m *Manager) dropSessions(engine, db string) {
	for _, s := range m.pickSessions(func(s *Session) bool { return s.Engine == engine && s.db == db }) {
		select {
		case <-m.CloseSession(s):
		case <-time.After(6 * time.Second):
		}
	}
}

// Maintain закрывает забытые сеансы.
func (m *Manager) Maintain(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.expire(time.Now().Add(-sessionIdle))
		}
	}
}

// ---------- выполнение ----------

type Script struct {
	Text     string            `json:"text"`
	Cursor   *int              `json:"cursor"` // выполнить только запрос под курсором
	Line     int               `json:"line"`   // с какой строки редактора взят текст
	Params   map[string]string `json:"params"`
	Confirm  bool              `json:"confirm"`
	ReadOnly bool              `json:"readonly"`
	Explain  string            `json:"explain"` // plan или analyze
	Continue bool              `json:"continue"`
	Timeout  int               `json:"timeout"` // секунды
}

// Ask — что спросить у человека до выполнения.
type Ask struct {
	Params []string `json:"params,omitempty"`
	Danger []Risk   `json:"danger,omitempty"`
}

type Risk struct {
	SQL string `json:"sql"`
	Why string `json:"why"`
}

// Event — строка потока результатов.
type Event struct {
	T        string    `json:"t"` // start, cols, rows, end, error, done
	SQL      string    `json:"sql,omitempty"`
	Line     int       `json:"line,omitempty"`
	Columns  []*Column `json:"columns,omitempty"`
	Table    *Ref      `json:"table,omitempty"` // результат можно править
	Key      []string  `json:"key,omitempty"`
	Rows     [][]any   `json:"rows,omitempty"`
	Keys     []string  `json:"keys,omitempty"`
	N        int64     `json:"n"`
	More     bool      `json:"more,omitempty"`
	Affected *int64    `json:"affected,omitempty"`
	InsertID int64     `json:"insert_id,omitempty"`
	MS       float64   `json:"ms"`
	Notes    []string  `json:"notes,omitempty"`
	Error    string    `json:"error,omitempty"`
	Stopped  bool      `json:"stopped,omitempty"`
	Tx       string    `json:"tx,omitempty"` // open, failed
	DB       string    `json:"db,omitempty"`
	Closed   bool      `json:"closed,omitempty"`
}

// Prepare делит текст, подставляет параметры и решает, нужно ли что-то спросить.
func (s *Session) Prepare(sc Script) ([]Stmt, *Ask, error) {
	list := Split(s.Engine, sc.Text)
	if len(list) == 0 {
		return nil, nil, errors.New("запрос пустой")
	}
	if sc.Cursor != nil {
		list = []Stmt{*At(sc.Text, list, *sc.Cursor)}
	}
	if len(list) > 5000 {
		return nil, nil, errors.New("слишком много запросов: воспользуйтесь импортом")
	}
	var ask Ask
	seen := map[string]bool{}
	for i := range list {
		for _, p := range list[i].Params() {
			if _, ok := sc.Params[p]; !ok && !seen[p] {
				seen[p] = true
				ask.Params = append(ask.Params, p)
			}
		}
	}
	if len(ask.Params) > 0 {
		return nil, &ask, nil
	}
	for i := range list {
		if sc.Line > 1 {
			list[i].Line += sc.Line - 1
		}
		var err error
		if list[i], err = list[i].Bind(s.Engine, sc.Params); err != nil {
			return nil, nil, err
		}
		if err := s.allowed(&list[i], sc); err != nil {
			return nil, nil, fmt.Errorf("строка %d: %w", list[i].Line, err)
		}
		if why := list[i].Danger(); why != "" && !sc.Confirm && !sc.ReadOnly && sc.Explain != "plan" {
			ask.Danger = append(ask.Danger, Risk{clip(list[i].Text, 300), why})
		}
	}
	if len(ask.Danger) > 0 {
		return nil, &ask, nil
	}
	return list, nil, nil
}

func (s *Session) allowed(st *Stmt, sc Script) error {
	if s.Engine == Postgres && st.Head() == "COPY" && st.has("STDIN", "STDOUT") {
		return errors.New("COPY через stdin и stdout здесь не работает: есть импорт и экспорт")
	}
	if s.Engine == MySQL && st.Head() == "LOAD" && st.has("LOCAL") {
		return errors.New("LOAD DATA LOCAL здесь не работает: есть импорт")
	}
	if sc.Explain == "analyze" {
		if v := st.verb(); v != "SELECT" && v != "TABLE" && v != "VALUES" {
			return errors.New("замер выполняет запрос на самом деле, поэтому доступен только для SELECT")
		}
	}
	return nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Run выполняет запросы по порядку. Отмена ctx и срок останавливают запрос на сервере, сеанс при этом остаётся.
func (s *Session) Run(ctx context.Context, list []Stmt, sc Script, emit func(*Event) error) error {
	if !s.run.TryLock() {
		return errors.New("в этой вкладке уже выполняется запрос")
	}
	defer s.run.Unlock()
	limit := time.Duration(sc.Timeout) * time.Second
	if limit <= 0 || limit > 24*time.Hour {
		limit = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	s.m.mu.Lock()
	s.busy, s.stop = true, cancel
	s.m.mu.Unlock()
	defer func() {
		s.m.mu.Lock()
		s.busy, s.stop, s.used = false, nil, time.Now()
		s.m.mu.Unlock()
	}()
	if err := s.setReadOnly(sc.ReadOnly); err != nil {
		return s.lost(err)
	}
	for i := range list {
		st := &list[i]
		if err := emit(&Event{T: "start", SQL: clip(st.Text, 2000), Line: st.Line}); err != nil {
			return err
		}
		s.quiet = i+1 < len(list) && countsRe.MatchString(list[i+1].Text)
		start := time.Now()
		ev, err := s.exec(ctx, st, sc.Explain, emit)
		if err == nil {
			ev.T, ev.MS, ev.Notes = "end", float64(time.Since(start).Microseconds())/1000, s.takeNotes()
			err = emit(ev)
			if err != nil {
				return err
			}
			continue
		}
		stopped := ctx.Err() != nil
		if stopped && s.pg == nil {
			_ = s.simple("DO 0") // остановка могла опоздать: пусть попадёт сюда, а не в следующий запрос
		}
		out := &Event{T: "error", Error: ErrText(ctxErr(ctx, err)), Line: errLine(st, err), MS: float64(time.Since(start).Microseconds()) / 1000, Stopped: stopped, Notes: s.takeNotes()}
		if s.gone(err) {
			out.Closed = true
			s.m.CloseSession(s)
		}
		if e := emit(out); e != nil {
			return e
		}
		if out.Closed {
			return nil
		}
		if stopped || !sc.Continue {
			break
		}
	}
	done := &Event{T: "done"}
	done.Tx, done.DB = s.state()
	return emit(done)
}

func (s *Session) lost(err error) error {
	if s.gone(err) {
		s.m.CloseSession(s)
		return ErrNoSession
	}
	return err
}

// gone: подключения больше нет.
func (s *Session) gone(err error) bool {
	if s.pg != nil {
		return s.pg.IsClosed()
	}
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, sql.ErrConnDone)
}

func (s *Session) simple(q string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if s.pg != nil {
		_, err := s.pg.Exec(ctx, q).ReadAll()
		return err
	}
	_, err := s.my.ExecContext(ctx, q)
	return err
}

func (s *Session) setReadOnly(on bool) error {
	if on == s.readonly {
		return nil
	}
	if tx, _ := s.state(); tx != "" {
		return errors.New("сначала завершите транзакцию (COMMIT или ROLLBACK), потом меняйте режим «Только чтение»")
	}
	q := map[bool]string{true: "SET SESSION TRANSACTION READ ONLY", false: "SET SESSION TRANSACTION READ WRITE"}[on]
	if s.pg != nil {
		q = map[bool]string{true: "SET default_transaction_read_only = on", false: "SET default_transaction_read_only = off"}[on]
	}
	if err := s.simple(q); err != nil {
		return err
	}
	s.readonly = on
	return nil
}

// state: открыта ли транзакция и какая база выбрана.
func (s *Session) state() (tx, db string) {
	if s.pg != nil {
		switch s.pg.TxStatus() {
		case 'T':
			tx = "open"
		case 'E':
			tx = "failed"
		}
		return tx, s.db
	}
	// Признак транзакции сервер MySQL присылает с каждым ответом; наружу драйвер его не отдаёт.
	_ = s.my.Raw(func(c any) error {
		if v := reflect.Indirect(reflect.ValueOf(c)); v.Kind() == reflect.Struct {
			if f := v.FieldByName("status"); f.IsValid() && f.CanUint() && f.Uint()&1 != 0 {
				tx = "open"
			}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var name sql.NullString
	if s.my.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&name) == nil {
		s.db = name.String
	}
	return tx, s.db
}

func (s *Session) takeNotes() []string {
	n := s.notes
	s.notes = nil
	return n
}

var myLineRe = regexp.MustCompile(` at line (\d+)$`)

// errLine — строка редактора, на которую указывает сервер.
func errLine(st *Stmt, err error) int {
	var pg *pgconn.PgError
	var my *mysql.MySQLError
	switch {
	case errors.As(err, &pg) && pg.Position > 0:
		n := 0
		line := st.Line
		for _, r := range st.Text {
			if n++; n >= int(pg.Position) {
				break
			}
			if r == '\n' {
				line++
			}
		}
		return line
	case errors.As(err, &my):
		if m := myLineRe.FindStringSubmatch(my.Message); m != nil {
			return st.Line + int(atoi(m[1])) - 1
		}
	}
	return st.Line
}

// sink собирает строки результата, режет длинное и отправляет порциями.
type sink struct {
	s     *Session
	emit  func(*Event) error
	cols  []*Column
	key   []int
	rows  [][]any
	keys  []string
	n     int64
	size  int
	last  time.Time
	limit int
	whole bool
	conv  []func([]byte) []byte
}

func (k *sink) full() bool { return k.n >= int64(k.limit) || k.size > resultBytes }

func (k *sink) add(v [][]byte) error {
	row := make([]any, len(v))
	for i, x := range v {
		if x == nil {
			continue
		}
		if k.conv[i] != nil {
			x = k.conv[i](x)
		}
		c, size := k.cols[i], int64(len(x))
		if c.Kind == kBin {
			if k.s.Engine == Postgres {
				size = int64(len(x)-2) / 2
				x = x[:min(len(x), 2+2*binSniff)]
			} else {
				x = x[:min(len(x), binSniff)]
			}
		} else if len(x) > resultCell && !k.whole {
			x = []byte(strings.ToValidUTF8(string(x[:resultCell]), ""))
		} else {
			size = 0
		}
		row[i] = cell(k.s.Engine, c, x, size)
		k.size += len(x) + 8
	}
	if k.key != nil {
		id := make([][]byte, len(k.key))
		for i, j := range k.key {
			id[i] = bytesOf(k.s.Engine, k.cols[j], v[j])
		}
		k.keys = append(k.keys, encKey(id))
	}
	k.rows = append(k.rows, row)
	k.n++
	if len(k.rows) >= 200 || time.Since(k.last) > 300*time.Millisecond {
		return k.flush()
	}
	return nil
}

func (k *sink) flush() error {
	k.last = time.Now()
	if len(k.rows) == 0 {
		return nil
	}
	e := &Event{T: "rows", Rows: k.rows, Keys: k.keys}
	k.rows, k.keys = nil, nil
	return k.emit(e)
}

// open сообщает столбцы и выясняет, можно ли править результат.
func (k *sink) open(st *Stmt, cols []*Column, explain string) error {
	k.cols, k.last = cols, time.Now()
	k.limit, k.whole = ResultRows, explain != ""
	if k.conv == nil {
		k.conv = make([]func([]byte) []byte, len(cols))
	}
	e := &Event{T: "cols", Columns: cols}
	if explain == "" {
		if ref, key := k.s.editable(st, cols); ref != nil {
			e.Table = ref
			for _, name := range key {
				for i, c := range k.cols {
					if c.Name == name {
						k.key = append(k.key, i)
						break
					}
				}
			}
			e.Key = key
		}
	}
	return k.emit(e)
}

// editable сопоставляет результат с таблицей. Столбцы результата заменяются столбцами таблицы, если все совпали.
func (s *Session) editable(st *Stmt, cols []*Column) (*Ref, []string) {
	src := st.table(s.Engine)
	if src == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := src.ref
	r.DB = strOr(r.DB, s.db)
	if s.Engine == Postgres {
		if r.Schema == "" {
			r.Schema = "public"
			// имя без схемы ищется по search_path этого сеанса
			if s.pg.TxStatus() == 'E' {
				return nil, nil
			}
			res := s.pg.ExecParams(ctx, "SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.oid=to_regclass($1)", [][]byte{[]byte(Quote(Postgres, r.Name))}, nil, nil, nil).Read()
			if res.Err != nil || len(res.Rows) == 0 {
				return nil, nil
			}
			r.Schema = string(res.Rows[0][0])
		}
	}
	if r.DB == "" {
		return nil, nil
	}
	tcols, key, err := s.m.base(ctx, s.Engine, r)
	if err != nil || len(key) == 0 {
		return nil, nil
	}
	by := colMap(tcols)
	var want []*Column
	for _, n := range src.cols {
		if n == "*" {
			want = append(want, tcols...)
			continue
		}
		want = append(want, by[n])
	}
	if len(want) != len(cols) {
		return nil, nil
	}
	seen := map[string]bool{}
	for i, c := range want {
		if c == nil || seen[c.Name] {
			cols[i].Generated = "—" // вычисляемое или повторное: только чтение
			if c != nil {
				cols[i].Name += " (ещё раз)"
			}
			continue
		}
		if c.Name != cols[i].Name {
			return nil, nil
		}
		seen[c.Name] = true
	}
	for _, k := range key {
		if !seen[k] {
			return nil, nil
		}
	}
	for i, c := range want {
		if c != nil && cols[i].Generated == "" {
			d := *c
			if (cols[i].Kind == kBin) != (d.Kind == kBin) { // геометрия приходит байтами
				d.Kind = cols[i].Kind
				d.Generated = "—"
			}
			cols[i] = &d
		}
	}
	return &r, key
}

func (s *Session) exec(ctx context.Context, st *Stmt, explain string, emit func(*Event) error) (*Event, error) {
	q := st.Text
	if explain != "" {
		if h := st.Head(); h == "EXPLAIN" || h == "ANALYZE" {
			return nil, errors.New("запрос уже начинается с " + h)
		}
		q = s.explainSQL(ctx, explain) + q
	}
	if s.pg != nil {
		return s.execPG(ctx, st, q, explain, emit)
	}
	return s.execMySQL(ctx, st, q, explain, emit)
}

func (s *Session) explainSQL(ctx context.Context, mode string) string {
	if s.pg != nil {
		if mode == "analyze" {
			return "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "
		}
		return "EXPLAIN (FORMAT JSON) "
	}
	if mode == "analyze" {
		if maria, _ := s.m.isMaria(ctx); maria {
			return "ANALYZE FORMAT=JSON "
		}
		return "EXPLAIN ANALYZE "
	}
	return "EXPLAIN FORMAT=JSON "
}

// watch останавливает запрос на сервере при отмене. Возвращённая функция ждёт, пока отмена дойдёт, чтобы не задеть следующий запрос.
func watch(ctx context.Context, cancelQuery, kill func()) func() {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		for i := 0; ; i++ {
			cancelQuery()
			select {
			case <-done:
				return
			case <-time.After(5 * time.Second):
				if i == 1 { // запрос не останавливается: рвём связь
					kill()
					return
				}
			}
		}
	}()
	return func() { close(done); <-finished }
}

// ---------- MySQL ----------

var myReads = map[string]bool{"SELECT": true, "TABLE": true, "VALUES": true}
var myWrites = map[string]bool{"INSERT": true, "REPLACE": true, "UPDATE": true, "DELETE": true, "CREATE": true, "ALTER": true, "DROP": true, "TRUNCATE": true, "RENAME": true, "GRANT": true, "REVOKE": true, "SET": true, "USE": true, "BEGIN": true, "START": true, "COMMIT": true, "ROLLBACK": true, "LOAD": true, "SAVEPOINT": true, "RELEASE": true, "LOCK": true, "UNLOCK": true, "FLUSH": true}

var countsRe = regexp.MustCompile(`(?i)\b(ROW_COUNT|FOUND_ROWS)\s*\(`)

func (s *Session) killQuery() {
	_, kill, err := s.m.mysqlPool()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = kill.ExecContext(ctx, "KILL QUERY "+strconv.FormatInt(s.myID, 10))
}

func (s *Session) execMySQL(ctx context.Context, st *Stmt, q, explain string, emit func(*Event) error) (*Event, error) {
	bg := context.Background() // отмена через контекст закрыла бы подключение
	verb := st.verb()
	if explain == "" {
		limit := "DEFAULT"
		if myReads[verb] {
			limit = strconv.Itoa(ResultRows + 1)
		}
		if limit != s.limit && !countsRe.MatchString(q) {
			if _, err := s.my.ExecContext(bg, "SET SESSION sql_select_limit="+limit); err != nil {
				return nil, err
			}
			s.limit = limit
		}
	}
	kill := func() { _, k, _ := s.m.mysqlPool(); killMySQL(k, s.myID) }
	stop := watch(ctx, s.killQuery, kill)
	stopped := false
	finish := func() {
		if !stopped {
			stopped = true
			stop()
		}
	}
	defer finish()
	ev := &Event{}
	if explain == "" && myWrites[verb] && !st.has("RETURNING") && !(s.Engine == MySQL && verb == "SET" && st.has("STATEMENT")) {
		r, err := s.my.ExecContext(bg, q)
		if err != nil {
			return nil, err
		}
		n, _ := r.RowsAffected()
		switch verb {
		case "INSERT", "REPLACE", "UPDATE", "DELETE", "LOAD":
			ev.Affected = &n
		case "CREATE", "ALTER":
			if n > 0 {
				ev.Affected = &n
			}
		}
		if verb == "INSERT" || verb == "REPLACE" {
			ev.InsertID, _ = r.LastInsertId()
		}
		finish()
		s.warnings()
		return ev, nil
	}
	rows, err := s.my.QueryContext(bg, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for {
		ct, err := rows.ColumnTypes()
		if err != nil {
			return nil, err
		}
		if len(ct) > 0 {
			if err := s.readMySQL(st, rows, ct, explain, emit, ev); err != nil {
				return nil, err
			}
		}
		if ev.More && myReads[st.verb()] || !rows.NextResultSet() {
			break
		}
	}
	if err := rows.Err(); err != nil && !ev.More {
		return nil, err
	}
	rows.Close()
	finish()
	s.warnings()
	return ev, nil
}

func (s *Session) readMySQL(st *Stmt, rows *sql.Rows, ct []*sql.ColumnType, explain string, emit func(*Event) error, ev *Event) error {
	cols := myFields(ct)
	k := &sink{s: s, emit: emit, conv: make([]func([]byte) []byte, len(ct))}
	for i, c := range cols {
		if explain != "" {
			c.Kind = kText
		}
		if c.Kind == kBit {
			k.conv[i] = bitText
		}
	}
	if err := k.open(st, cols, explain); err != nil {
		return err
	}
	raw, ptr, vals := make([]sql.RawBytes, len(cols)), make([]any, len(cols)), make([][]byte, len(cols))
	for i := range raw {
		ptr[i] = &raw[i]
	}
	for rows.Next() {
		if k.full() {
			ev.More = true
			cut := myReads[st.verb()] || st.Head() == "SHOW"
			if cut { // остаток длинного результата не вычитываем; процедуру прерывать нельзя
				s.killQuery()
			}
			for rows.Next() {
			}
			var my *mysql.MySQLError
			if err := rows.Err(); err != nil && !errors.As(err, &my) {
				return err
			}
			if cut {
				rows.Close()
			}
			if cut {
				_ = s.simple("DO 0")
			}
			break
		}
		if err := rows.Scan(ptr...); err != nil {
			return err
		}
		for i := range raw {
			vals[i] = raw[i]
		}
		if err := k.add(vals); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil && !ev.More {
		return err
	}
	ev.N = k.n
	return k.flush()
}

// myFields — столбцы произвольного ответа MySQL.
func myFields(ct []*sql.ColumnType) []*Column {
	cols := make([]*Column, len(ct))
	for i, t := range ct {
		typ := strings.ToLower(t.DatabaseTypeName())
		if rest, ok := strings.CutPrefix(typ, "unsigned "); ok {
			typ = rest + " unsigned"
		}
		kind, _ := myKind(strings.TrimSuffix(typ, " unsigned"))
		if kind == kGeo {
			kind = kBin
		}
		null, _ := t.Nullable()
		cols[i] = &Column{Name: t.Name(), Type: typ, Kind: kind, Null: null}
	}
	return cols
}

func bitText(v []byte) []byte {
	var n uint64
	for _, b := range v {
		n = n<<8 | uint64(b)
	}
	return []byte(strconv.FormatUint(n, 10))
}

// warnings дописывает предупреждения последнего запроса.
func (s *Session) warnings() {
	if s.quiet {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := s.my.QueryContext(ctx, "SHOW WARNINGS LIMIT 20")
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var level, code, msg string
		if rows.Scan(&level, &code, &msg) == nil {
			s.notes = append(s.notes, level+": "+msg)
		}
	}
}

// ---------- PostgreSQL ----------

func (s *Session) execPG(ctx context.Context, st *Stmt, q, explain string, emit func(*Event) error) (*Event, error) {
	cancelQuery := func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.pg.CancelRequest(c)
	}
	stop := watch(ctx, cancelQuery, func() { _ = s.pg.Conn().Close() })
	defer stop()
	// Расширенный протокол с пределом строк: лишнее сервер не вычисляет и не передаёт, а транзакция не страдает.
	fe := s.pg.Frontend()
	fe.Send(&pgproto3.Parse{Query: q})
	fe.Send(&pgproto3.Bind{})
	fe.Send(&pgproto3.Describe{ObjectType: 'P'})
	fe.Send(&pgproto3.Sync{})
	if err := fe.Flush(); err != nil {
		return nil, err
	}
	var fields []pgproto3.FieldDescription
	var fail error
	bg := context.Background()
	for ready := false; !ready; {
		msg, err := s.pg.ReceiveMessage(bg)
		if err != nil {
			return nil, err
		}
		switch x := msg.(type) {
		case *pgproto3.RowDescription:
			for _, f := range x.Fields {
				f.Name = append([]byte{}, f.Name...)
				fields = append(fields, f)
			}
		case *pgproto3.ErrorResponse:
			fail = pgconn.ErrorResponseToPgError(x)
		case *pgproto3.ReadyForQuery:
			ready = true
		}
	}
	if fail != nil {
		return nil, fail
	}
	k := &sink{s: s, emit: emit, limit: ResultRows}
	if fields != nil {
		cols := s.pgFields(fields)
		if err := k.open(st, cols, explain); err != nil {
			return nil, err
		}
	}
	// Разбор и выполнение раздельны: между ними читались типы и ключ таблицы.
	fe.Send(&pgproto3.Parse{Query: q})
	fe.Send(&pgproto3.Bind{})
	fe.Send(&pgproto3.Execute{MaxRows: uint32(k.limit + 1)})
	fe.Send(&pgproto3.Sync{})
	if err := fe.Flush(); err != nil {
		return nil, err
	}
	ev := &Event{}
	var out error
	for {
		msg, err := s.pg.ReceiveMessage(bg)
		if err != nil {
			return nil, err
		}
		switch x := msg.(type) {
		case *pgproto3.DataRow:
			if fields == nil || out != nil {
				continue
			}
			if k.full() {
				ev.More = true
				continue
			}
			if out = k.add(x.Values); out != nil {
				go cancelQuery() // получателя больше нет
			}
		case *pgproto3.CopyInResponse:
			fe.Send(&pgproto3.CopyFail{Message: "COPY FROM STDIN"})
			if err := fe.Flush(); err != nil {
				return nil, err
			}
		case *pgproto3.CommandComplete:
			tag := pgconn.NewCommandTag(string(x.CommandTag))
			switch strings.Fields(tag.String() + " ")[0] {
			case "INSERT", "UPDATE", "DELETE", "MERGE", "COPY", "MOVE":
				n := tag.RowsAffected()
				ev.Affected = &n
			}
		case *pgproto3.ErrorResponse:
			fail = pgconn.ErrorResponseToPgError(x)
		case *pgproto3.ReadyForQuery:
			if fail != nil {
				return nil, fail
			}
			if out != nil {
				return nil, out
			}
			ev.N = k.n
			return ev, k.flush()
		}
	}
}

// pgFields описывает столбцы результата; названия типов читаются один раз за сеанс.
func (s *Session) pgFields(fs []pgproto3.FieldDescription) []*Column {
	var miss []string
	for _, f := range fs {
		if s.types[f.DataTypeOID] == nil {
			miss = append(miss, strconv.FormatUint(uint64(f.DataTypeOID), 10))
		}
	}
	if len(miss) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rows, _ := s.m.strs(ctx, Postgres, s.db, "SELECT oid::text, format_type(oid, NULL), typname, typcategory::text FROM pg_type WHERE oid IN ("+strings.Join(miss, ",")+")")
		for _, r := range rows {
			kind, _ := pgKind(r[1], r[3])
			s.types[uint32(atoi(r[0]))] = &Column{Type: r[1], Kind: kind, base: r[1]}
		}
	}
	out := make([]*Column, len(fs))
	for i, f := range fs {
		c := Column{Type: "тип " + strconv.FormatUint(uint64(f.DataTypeOID), 10), Kind: kOther}
		if t := s.types[f.DataTypeOID]; t != nil {
			c = *t
		}
		c.Name, c.Null = string(f.Name), true
		out[i] = &c
	}
	return out
}
