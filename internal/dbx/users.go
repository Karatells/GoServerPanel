package dbx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Пользователи MySQL и роли PostgreSQL: список, права, изменения. Любое изменение сначала превращается в список команд.

// Account — пользователь или роль.
type Account struct {
	Name   string   `json:"name"`
	Host   string   `json:"host,omitempty"`
	Login  bool     `json:"login"`
	Locked bool     `json:"locked,omitempty"`
	Super  bool     `json:"super,omitempty"`
	Plugin string   `json:"plugin,omitempty"`
	NoPass bool     `json:"no_pass,omitempty"` // войти можно без пароля
	Role   bool     `json:"role,omitempty"`    // роль MySQL
	System bool     `json:"system,omitempty"`  // служебная: менять нельзя
	DBs    []string `json:"dbs"`               // базы, на которые есть права; в PostgreSQL — которыми владеет
	// MySQL: ограничения в час и одновременно; PostgreSQL: conn
	Limits map[string]string `json:"limits,omitempty"`
	// PostgreSQL
	Attrs []string `json:"attrs,omitempty"`
	Until string   `json:"until,omitempty"`
	In    []string `json:"in,omitempty"` // входит в роли
}

// Right — права на один объект.
type Right struct {
	Level  string   `json:"level"`            // server, db, schema, table, column, future
	DB     string   `json:"db,omitempty"`     // имя для человека
	Mask   string   `json:"mask,omitempty"`   // MySQL: имя базы, как оно записано в правах
	Schema string   `json:"schema,omitempty"` // PostgreSQL
	Table  string   `json:"table,omitempty"`
	Cols   []string `json:"cols,omitempty"`
	Privs  []string `json:"privs"`
	Grant  bool     `json:"grant,omitempty"` // может передавать дальше
	Owner  bool     `json:"owner,omitempty"`
	Count  int      `json:"count,omitempty"` // PostgreSQL: сколько таблиц схемы с такими правами
	Total  int      `json:"total,omitempty"`
}

type AccountInfo struct {
	Account
	Rights  []Right  `json:"rights"`
	Grants  []string `json:"grants,omitempty"` // MySQL: SHOW GRANTS
	Members []string `json:"members,omitempty"`
}

var systemAccounts = map[string]bool{"mysql.sys": true, "mysql.session": true, "mysql.infoschema": true, "mariadb.sys": true}

func acct(name, host string) string { return Literal(MySQL, name) + "@" + Literal(MySQL, host) }

// grantee — запись пользователя в information_schema: кавычки внутри имени там не удваиваются.
func grantee(name, host string) string { return "'" + name + "'@'" + host + "'" }

var maskRe = strings.NewReplacer(`\_`, "_", `\%`, "%", `\\`, `\`)

func dbMask(db string) string {
	return strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(db)
}

func (m *Manager) userCols(ctx context.Context) (map[string]bool, error) {
	l, err := m.strs(ctx, MySQL, "", "SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = 'mysql' AND TABLE_NAME = 'user'")
	has := map[string]bool{}
	for _, r := range l {
		has[r[0]] = true
	}
	return has, err
}

var limitCols = [][2]string{{"queries", "max_questions"}, {"updates", "max_updates"}, {"connections", "max_connections"}, {"conn", "max_user_connections"}}

// Accounts — все пользователи сервера.
func (m *Manager) Accounts(ctx context.Context, engine string) ([]Account, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	out := []Account{}
	if engine == Postgres {
		l, err := m.strs(ctx, engine, "postgres", `SELECT r.rolname, r.rolcanlogin::text, r.rolsuper::text, concat_ws(',', CASE WHEN r.rolcreatedb THEN 'CREATEDB' END, CASE WHEN r.rolcreaterole THEN 'CREATEROLE' END, CASE WHEN r.rolreplication THEN 'REPLICATION' END, CASE WHEN r.rolbypassrls THEN 'BYPASSRLS' END, CASE WHEN r.rolinherit THEN 'INHERIT' END), r.rolconnlimit::text, COALESCE(r.rolvaliduntil::text, ''), (a.rolpassword IS NULL)::text,
COALESCE((SELECT string_agg(datname, E'\x01' ORDER BY datname) FROM pg_database WHERE datdba = r.oid AND NOT datistemplate), ''),
COALESCE((SELECT string_agg(g.rolname, E'\x01' ORDER BY g.rolname) FROM pg_auth_members x JOIN pg_roles g ON g.oid = x.roleid WHERE x.member = r.oid), '')
FROM pg_roles r JOIN pg_authid a ON a.oid = r.oid WHERE r.rolname !~ '^pg_' ORDER BY 1`)
		if err != nil {
			return nil, err
		}
		for _, r := range l {
			a := Account{Name: r[0], Login: r[1][0] == 't', Super: r[2][0] == 't', Until: r[5], NoPass: r[6][0] == 't', DBs: split1(r[7]), In: split1(r[8]), System: r[0] == m.PGUser}
			a.Locked = !a.Login && !a.NoPass // у групп прав пароля нет
			if r[3] != "" {
				a.Attrs = strings.Split(r[3], ",")
			}
			if r[4] != "-1" {
				a.Limits = map[string]string{"conn": r[4]}
			}
			out = append(out, a)
		}
		return out, nil
	}
	has, err := m.userCols(ctx)
	if err != nil {
		return nil, err
	}
	pick := func(c, d string) string {
		if has[c] {
			return "u." + c
		}
		return d
	}
	locked, from := "u.account_locked", " FROM mysql.user u"
	if !has["account_locked"] {
		locked, from = "IF(JSON_VALUE(p.Priv, '$.account_locked') IN ('1','true'), 'Y', 'N')", " FROM mysql.user u LEFT JOIN mysql.global_priv p ON p.User = u.User AND p.Host = u.Host"
	}
	q := "SELECT u.User, u.Host, u.Super_priv, u.plugin, IF(u.authentication_string = '' AND u.plugin NOT LIKE '%socket%', 'Y', 'N'), " + locked + ", " + pick("is_role", "'N'")
	for _, c := range limitCols {
		q += ", u." + c[1]
	}
	l, err := m.strs(ctx, engine, "", q+from+" ORDER BY 1, 2")
	if err != nil {
		return nil, err
	}
	dbs := map[string][]string{}
	g, err := m.strs(ctx, engine, "", "SELECT GRANTEE, TABLE_SCHEMA FROM information_schema.SCHEMA_PRIVILEGES WHERE PRIVILEGE_TYPE <> 'USAGE' GROUP BY 1, 2 UNION SELECT GRANTEE, TABLE_SCHEMA FROM information_schema.TABLE_PRIVILEGES GROUP BY 1, 2")
	if err != nil {
		return nil, err
	}
	for _, r := range g {
		if n := maskRe.Replace(r[1]); !slices.Contains(dbs[r[0]], n) {
			dbs[r[0]] = append(dbs[r[0]], n)
		}
	}
	for _, r := range l {
		a := Account{Name: r[0], Host: r[1], Super: r[2] == "Y", Plugin: r[3], NoPass: r[4] == "Y" && r[6] != "Y", Locked: r[5] == "Y" && r[6] != "Y", Role: r[6] == "Y", DBs: dbs[grantee(r[0], r[1])], System: systemAccounts[r[0]] || m.Remote != nil && r[0] == m.Remote.User || strings.HasPrefix(r[0], "gsp_import_")}
		a.Login = !a.Role && !a.Locked
		sort.Strings(a.DBs)
		for i, c := range limitCols {
			if v := r[7+i]; v != "0" && v != "" {
				if a.Limits == nil {
					a.Limits = map[string]string{}
				}
				a.Limits[c[0]] = v
			}
		}
		if a.DBs == nil {
			a.DBs = []string{}
		}
		out = append(out, a)
	}
	return out, nil
}

func split1(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, "\x01")
}

func (m *Manager) account(ctx context.Context, engine, name, host string) (*Account, error) {
	l, err := m.Accounts(ctx, engine)
	if err != nil {
		return nil, err
	}
	for i := range l {
		if l[i].Name == name && (engine == Postgres || l[i].Host == host) {
			return &l[i], nil
		}
	}
	return nil, errors.New("такого пользователя нет")
}

// Account — права пользователя. db — база PostgreSQL, права внутри которой надо показать.
func (m *Manager) Account(ctx context.Context, engine, name, host, db string) (*AccountInfo, error) {
	a, err := m.account(ctx, engine, name, host)
	if err != nil {
		return nil, err
	}
	out := &AccountInfo{Account: *a, Rights: []Right{}}
	if engine == Postgres {
		return out, m.pgRights(ctx, out, db)
	}
	g := grantee(name, host)
	at := map[string]int{}
	add := func(key string, r Right, priv string, grant bool) {
		i, ok := at[key]
		if !ok {
			i = len(out.Rights)
			at[key] = i
			out.Rights = append(out.Rights, r)
		}
		if priv != "USAGE" {
			out.Rights[i].Privs = append(out.Rights[i].Privs, priv)
		}
		out.Rights[i].Grant = out.Rights[i].Grant || grant
	}
	l, err := m.strs(ctx, engine, "", `SELECT 'server' l, '' s, '' t, '' c, PRIVILEGE_TYPE p, IS_GRANTABLE g FROM information_schema.USER_PRIVILEGES WHERE GRANTEE = ?
UNION ALL SELECT 'db', TABLE_SCHEMA, '', '', PRIVILEGE_TYPE, IS_GRANTABLE FROM information_schema.SCHEMA_PRIVILEGES WHERE GRANTEE = ?
UNION ALL SELECT 'table', TABLE_SCHEMA, TABLE_NAME, '', PRIVILEGE_TYPE, IS_GRANTABLE FROM information_schema.TABLE_PRIVILEGES WHERE GRANTEE = ?
UNION ALL SELECT 'column', TABLE_SCHEMA, TABLE_NAME, GROUP_CONCAT(COLUMN_NAME ORDER BY 1 SEPARATOR 0x01), PRIVILEGE_TYPE, MAX(IS_GRANTABLE) FROM information_schema.COLUMN_PRIVILEGES WHERE GRANTEE = ? GROUP BY TABLE_SCHEMA, TABLE_NAME, PRIVILEGE_TYPE`, g, g, g, g)
	if err != nil {
		return nil, err
	}
	for _, r := range l {
		x := Right{Level: r[0], DB: r[1], Table: r[2], Privs: []string{}}
		if r[0] == "db" {
			x.DB, x.Mask = maskRe.Replace(r[1]), r[1]
		}
		key := r[0] + "\x00" + r[1] + "\x00" + r[2]
		if r[0] == "column" {
			x.Cols = split1(r[3])
			key += "\x00" + r[4]
		}
		add(key, x, r[4], r[5] == "YES")
	}
	sg, err := m.strs(ctx, engine, "", "SHOW GRANTS FOR "+acct(name, host))
	if err != nil {
		return nil, err
	}
	for _, r := range sg {
		// хеш пароля показывать незачем
		out.Grants = append(out.Grants, hashRe.ReplaceAllString(r[0], "$1 '…'"))
	}
	return out, nil
}

var hashRe = regexp.MustCompile(`(?i)(IDENTIFIED BY PASSWORD|\b(?:USING|AS))\s+'[^']*'`)

func (m *Manager) pgRights(ctx context.Context, out *AccountInfo, db string) error {
	l, err := m.strs(ctx, Postgres, "postgres", "SELECT r.rolname FROM pg_auth_members x JOIN pg_roles r ON r.oid = x.member JOIN pg_roles g ON g.oid = x.roleid WHERE g.rolname = $1 ORDER BY 1", out.Name)
	if err != nil {
		return err
	}
	for _, r := range l {
		out.Members = append(out.Members, r[0])
	}
	l, err = m.strs(ctx, Postgres, "postgres", `SELECT d.datname, (d.datdba = r.oid)::text, COALESCE((SELECT string_agg(a.privilege_type, ',' ORDER BY a.privilege_type) FROM aclexplode(d.datacl) a WHERE a.grantee = r.oid), ''), COALESCE((SELECT bool_or(a.is_grantable) FROM aclexplode(d.datacl) a WHERE a.grantee = r.oid), false)::text
FROM pg_database d, pg_roles r WHERE r.rolname = $1 AND NOT d.datistemplate ORDER BY 1`, out.Name)
	if err != nil {
		return err
	}
	for _, r := range l {
		if own := r[1][0] == 't'; own || r[2] != "" || r[0] == db {
			out.Rights = append(out.Rights, Right{Level: "db", DB: r[0], Owner: own, Privs: comma(r[2]), Grant: r[3][0] == 't' && r[2] != ""})
		}
	}
	if db == "" {
		return nil
	}
	l, err = m.strs(ctx, Postgres, db, `WITH me AS (SELECT oid FROM pg_roles WHERE rolname = $1),
n AS (SELECT oid, nspname, nspowner, nspacl FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema'),
c AS (SELECT c.oid, c.relnamespace, c.relname, c.relowner, COALESCE((SELECT string_agg(a.privilege_type, ',' ORDER BY a.privilege_type) FROM aclexplode(c.relacl) a, me WHERE a.grantee = me.oid), '') p FROM pg_class c JOIN n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p','v','m','f'))
SELECT 'schema', n.nspname, '', (n.nspowner = me.oid)::text, COALESCE((SELECT string_agg(a.privilege_type, ',' ORDER BY a.privilege_type) FROM aclexplode(n.nspacl) a WHERE a.grantee = me.oid), ''), 0, 0 FROM n, me
UNION ALL SELECT 'table', n.nspname, CASE WHEN count(*) = 1 THEN min(c.relname) ELSE '' END, (c.relowner = me.oid)::text, c.p, count(*), (SELECT count(*) FROM c c2 WHERE c2.relnamespace = n.oid) FROM c JOIN n ON n.oid = c.relnamespace, me WHERE c.p <> '' OR c.relowner = me.oid GROUP BY n.oid, n.nspname, c.p, (c.relowner = me.oid)
UNION ALL SELECT 'future', COALESCE(n.nspname, ''), pg_get_userbyid(d.defaclrole), 'false', string_agg(a.privilege_type, ',' ORDER BY a.privilege_type), 0, 0 FROM pg_default_acl d LEFT JOIN pg_namespace n ON n.oid = d.defaclnamespace, aclexplode(d.defaclacl) a, me WHERE d.defaclobjtype = 'r' AND a.grantee = me.oid GROUP BY 2, 3
ORDER BY 2, 1`, out.Name)
	if err != nil {
		return err
	}
	for _, r := range l {
		out.Rights = append(out.Rights, Right{Level: r[0], DB: db, Schema: r[1], Table: r[2], Owner: r[3][0] == 't', Privs: comma(r[4]), Count: int(atoi(r[5])), Total: int(atoi(r[6]))})
	}
	return nil
}

func comma(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// AccountOp — изменение пользователя.
type AccountOp struct {
	Op     string            `json:"op"` // create, password, rename, lock, unlock, limits, attrs, member, unmember, owner, grant, preset, revoke, drop
	Name   string            `json:"name"`
	Host   string            `json:"host"`
	To     string            `json:"to"`
	ToHost string            `json:"to_host"`
	Pass   string            `json:"pass"`
	Auth   string            `json:"auth"` // MySQL: пусто — по умолчанию, native, socket
	Attrs  map[string]bool   `json:"attrs"`
	Until  string            `json:"until"`
	Limits map[string]string `json:"limits"`
	Right  Right             `json:"right"`
	Preset string            `json:"preset"` // site, read, all
	Future bool              `json:"future"` // PostgreSQL: и для будущих таблиц
}

type accStmt struct{ db, sql string }

// AccountPlan — что будет выполнено. В показанных командах пароль скрыт.
type AccountPlan struct {
	SQL  []string `json:"sql"`
	Warn []string `json:"warn"`
	run  []accStmt
}

var (
	privRe = regexp.MustCompile(`^[A-Z][A-Z_ ]{1,60}$`)
	hostRe = regexp.MustCompile(`^[A-Za-z0-9.:%_/-]{1,255}$`)
	// SitePrivs — всё, что нужно движку сайта в своей базе.
	SitePrivs = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "INDEX", "ALTER", "REFERENCES", "CREATE TEMPORARY TABLES", "LOCK TABLES", "CREATE VIEW", "SHOW VIEW", "TRIGGER", "CREATE ROUTINE", "ALTER ROUTINE", "EXECUTE", "EVENT"}
	pgAttrs   = []string{"LOGIN", "SUPERUSER", "CREATEDB", "CREATEROLE", "REPLICATION", "BYPASSRLS", "INHERIT"}
	pgPrivs   = map[string][]string{"db": {"CONNECT", "CREATE", "TEMPORARY"}, "schema": {"USAGE", "CREATE"}, "table": {"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER", "MAINTAIN"}}
)

func checkPass(s string) error {
	switch {
	case len(s) < 8:
		return errors.New("пароль короче 8 символов")
	case len(s) > 128 || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 127 }):
		return errors.New("в пароле недопустимые символы, или он длиннее 128")
	}
	return nil
}

// PlanAccount превращает намерение в команды.
func (m *Manager) PlanAccount(ctx context.Context, engine string, o AccountOp) (*AccountPlan, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	p := &AccountPlan{SQL: []string{}, Warn: []string{}}
	limit := map[string]int{MySQL: 80, Postgres: 63}[engine]
	name := func(s string) error {
		if s == "" || len(s) > limit || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 127 }) || engine == Postgres && strings.HasPrefix(s, "pg_") {
			return fmt.Errorf("некорректное имя %q", clip(s, 80))
		}
		return nil
	}
	if engine == MySQL && o.Host == "" {
		o.Host = "localhost"
	}
	for _, h := range []string{o.Host, o.ToHost} {
		if engine == MySQL && h != "" && !hostRe.MatchString(h) {
			return nil, fmt.Errorf("некорректный адрес %q", clip(h, 80))
		}
	}
	if err := name(o.Name); err != nil {
		return nil, err
	}
	var a *Account
	if o.Op != "create" {
		var err error
		if a, err = m.account(ctx, engine, o.Name, o.Host); err != nil {
			return nil, err
		}
		if a.System {
			return nil, errors.New("это служебная учётная запись: через неё работает сам сервер или панель")
		}
		if o.Name == "root" && engine == MySQL && o.Op != "password" {
			return nil, errors.New("через root работает панель: менять его можно только в SQL-редакторе")
		}
	}
	x := &accPlanner{m: m, ctx: ctx, engine: engine, o: o, p: p, a: a}
	if o.Op == "rename" {
		if err := name(o.To); err != nil {
			return nil, err
		}
	}
	var err error
	if engine == MySQL {
		err = x.mysql()
	} else {
		err = x.postgres()
	}
	if err != nil {
		return nil, err
	}
	if len(p.SQL) == 0 {
		return nil, errors.New("менять нечего")
	}
	return p, nil
}

// ApplyAccount выполняет план.
func (m *Manager) ApplyAccount(ctx context.Context, engine string, p *AccountPlan) error {
	if engine == MySQL {
		return m.write(ctx, engine, "", func(e execFn) error {
			for i, s := range p.run {
				if _, err := e(s.sql, nil); err != nil {
					if i > 0 {
						return fmt.Errorf("%s\nВыполнено команд: %d из %d", ErrText(err), i, len(p.run))
					}
					return err
				}
			}
			return nil
		})
	}
	for i := 0; i < len(p.run); { // подряд идущие команды одной базы — одной транзакцией
		j := i
		for j < len(p.run) && p.run[j].db == p.run[i].db {
			j++
		}
		part := p.run[i:j]
		err := m.write(ctx, engine, strOr(part[0].db, "postgres"), func(e execFn) error {
			for _, s := range part {
				if _, err := e(s.sql, nil); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		i = j
	}
	return nil
}

type accPlanner struct {
	m      *Manager
	ctx    context.Context
	engine string
	o      AccountOp
	a      *Account
	p      *AccountPlan
	secret string
}

func (x *accPlanner) add(db string, s ...string) {
	q := strings.Join(s, "")
	x.p.run = append(x.p.run, accStmt{db, q})
	if x.secret != "" {
		q = strings.ReplaceAll(q, x.secret, "'…'")
	}
	x.p.SQL = append(x.p.SQL, q)
}

func (x *accPlanner) warn(f string, a ...any) { x.p.Warn = append(x.p.Warn, fmt.Sprintf(f, a...)) }

func num(s string) (string, error) {
	if s == "" {
		return "0", nil
	}
	if len(s) > 9 || strings.Trim(s, "0123456789") != "" {
		return "", errors.New("ограничение — целое число")
	}
	return s, nil
}

func diff(old, want []string) (add, del []string) {
	for _, p := range want {
		if !slices.Contains(old, p) {
			add = append(add, p)
		}
	}
	for _, p := range old {
		if !slices.Contains(want, p) {
			del = append(del, p)
		}
	}
	return
}

func (x *accPlanner) mysql() error {
	o, me := x.o, acct(x.o.Name, x.o.Host)
	maria := false
	if v, err := x.m.strs(x.ctx, MySQL, "", "SELECT VERSION()"); err == nil {
		maria = strings.Contains(strings.ToLower(v[0][0]), "mariadb")
	}
	auth := func() (string, error) {
		if o.Auth == "socket" {
			if o.Host != "localhost" {
				return "", errors.New("вход по имени системного пользователя работает только с localhost")
			}
			if maria {
				return " IDENTIFIED VIA unix_socket", nil
			}
			return " IDENTIFIED WITH auth_socket", nil
		}
		if err := checkPass(o.Pass); err != nil {
			return "", err
		}
		x.secret = Literal(MySQL, o.Pass)
		if o.Auth == "native" && !maria {
			return " IDENTIFIED WITH mysql_native_password BY " + x.secret, nil
		}
		return " IDENTIFIED BY " + x.secret, nil
	}
	switch o.Op {
	case "create":
		s, err := auth()
		if err != nil {
			return err
		}
		x.add("", "CREATE USER ", me, s)
		if o.Host == "%" {
			x.warn("Войти можно будет с любого адреса. Если сервер баз открыт наружу, ограничьте адрес.")
		}
		if o.Preset != "" {
			return x.myPreset(me, nil)
		}
	case "password":
		s, err := auth()
		if err != nil {
			return err
		}
		x.add("", "ALTER USER ", me, s)
		if o.Name == "root" {
			x.warn("Если панель входит по паролю из /root/.my.cnf, его надо сменить и там.")
		}
	case "rename":
		to := acct(o.To, strOr(o.ToHost, o.Host))
		if to == me {
			return nil
		}
		x.add("", "RENAME USER ", me, " TO ", to)
		x.warn("Процедуры, триггеры и представления, созданные от имени %s, перестанут работать: в них записано старое имя.", me)
	case "lock":
		x.add("", "ALTER USER ", me, " ACCOUNT LOCK")
		x.warn("Открытые подключения не закроются, новые не пройдут.")
	case "unlock":
		x.add("", "ALTER USER ", me, " ACCOUNT UNLOCK")
	case "limits":
		var l []string
		for i, k := range []string{"queries", "updates", "connections", "conn"} {
			n, err := num(o.Limits[k])
			if err != nil {
				return err
			}
			l = append(l, []string{"MAX_QUERIES_PER_HOUR", "MAX_UPDATES_PER_HOUR", "MAX_CONNECTIONS_PER_HOUR", "MAX_USER_CONNECTIONS"}[i]+" "+n)
		}
		x.add("", "ALTER USER ", me, " WITH ", strings.Join(l, " "))
	case "drop":
		x.add("", "DROP USER ", me)
		n, err := x.m.strs(x.ctx, MySQL, "", "SELECT COUNT(*) FROM information_schema.ROUTINES WHERE DEFINER = ? UNION ALL SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE DEFINER = ? UNION ALL SELECT COUNT(*) FROM information_schema.VIEWS WHERE DEFINER = ?", o.Name+"@"+o.Host, o.Name+"@"+o.Host, o.Name+"@"+o.Host)
		if err != nil {
			return err
		}
		if c := atoi(n[0][0]) + atoi(n[1][0]) + atoi(n[2][0]); c > 0 {
			x.warn("От его имени работают процедуры, триггеры и представления (%d): они перестанут выполняться.", c)
		}
	case "grant", "preset", "revoke":
		info, err := x.m.Account(x.ctx, MySQL, o.Name, o.Host, "")
		if err != nil {
			return err
		}
		if o.Op == "preset" {
			return x.myPreset(me, info)
		}
		return x.myGrant(me, info, o.Op == "revoke")
	default:
		return errors.New("неизвестное действие")
	}
	return nil
}

func (x *accPlanner) myPreset(me string, info *AccountInfo) error {
	r := x.o.Right
	r.Level = "db"
	switch x.o.Preset {
	case "site":
		r.Privs = SitePrivs
	case "read":
		r.Privs = []string{"SELECT", "SHOW VIEW"}
	case "all":
		r.Privs = []string{"ALL PRIVILEGES"}
	default:
		return errors.New("неизвестный набор прав")
	}
	x.o.Right = r
	if info == nil {
		info = &AccountInfo{}
	}
	return x.myGrant(me, info, false)
}

func (x *accPlanner) myGrant(me string, info *AccountInfo, off bool) error {
	r := x.o.Right
	on := ""
	switch r.Level {
	case "server":
		on = "*.*"
	case "db":
		if r.DB == "" && r.Mask == "" {
			return errors.New("выберите базу")
		}
		mask := r.Mask
		if mask == "" {
			mask = dbMask(r.DB)
			for _, e := range info.Rights { // права могли выдать и без экранирования
				if e.Level == "db" && e.DB == r.DB {
					mask = e.Mask
				}
			}
		}
		r.Mask, on = mask, Quote(MySQL, mask)+".*"
	case "table", "column":
		if r.DB == "" || r.Table == "" {
			return errors.New("выберите таблицу")
		}
		on = Quote(MySQL, r.DB) + "." + Quote(MySQL, r.Table)
	default:
		return errors.New("неизвестный уровень прав")
	}
	for _, p := range r.Privs {
		if !privRe.MatchString(p) {
			return fmt.Errorf("неизвестное право %q", clip(p, 60))
		}
	}
	if r.Level == "column" {
		if len(r.Cols) == 0 || len(r.Privs) == 0 {
			return errors.New("выберите столбцы и права")
		}
		cols := " (" + names(MySQL, r.Cols) + ")"
		l := make([]string, len(r.Privs))
		for i, p := range r.Privs {
			if !slices.Contains([]string{"SELECT", "INSERT", "UPDATE", "REFERENCES"}, p) {
				return fmt.Errorf("право %s на отдельные столбцы не выдаётся", p)
			}
			l[i] = p + cols
		}
		if off {
			x.add("", "REVOKE ", strings.Join(l, ", "), " ON ", on, " FROM ", me)
		} else {
			x.add("", "GRANT ", strings.Join(l, ", "), " ON ", on, " TO ", me)
		}
		return nil
	}
	var old Right
	for _, e := range info.Rights {
		if e.Level == r.Level && (r.Level != "db" || e.Mask == r.Mask) && (r.Level != "table" || e.DB == r.DB && e.Table == r.Table) {
			old = e
		}
	}
	if off {
		r.Privs, r.Grant = nil, false
	}
	if slices.Contains(r.Privs, "ALL PRIVILEGES") {
		x.add("", "GRANT ALL PRIVILEGES ON ", on, " TO ", me, map[bool]string{true: " WITH GRANT OPTION"}[r.Grant])
		if old.Grant && !r.Grant {
			x.add("", "REVOKE GRANT OPTION ON ", on, " FROM ", me)
		}
	} else {
		add, del := diff(old.Privs, r.Privs)
		if len(del) > 0 {
			x.add("", "REVOKE ", strings.Join(del, ", "), " ON ", on, " FROM ", me)
		}
		if old.Grant && !r.Grant {
			x.add("", "REVOKE GRANT OPTION ON ", on, " FROM ", me)
		}
		if len(add) > 0 || r.Grant && !old.Grant {
			x.add("", "GRANT ", strOr(strings.Join(add, ", "), "USAGE"), " ON ", on, " TO ", me, map[bool]string{true: " WITH GRANT OPTION"}[r.Grant])
		}
	}
	if r.Level == "server" && !off {
		for _, p := range r.Privs {
			if slices.Contains([]string{"ALL PRIVILEGES", "SUPER", "FILE", "CREATE USER", "GRANT OPTION", "SHUTDOWN", "PROCESS"}, p) && !slices.Contains(old.Privs, p) {
				x.warn("%s — право уровня администратора: сайту оно не нужно.", p)
			}
		}
	}
	return nil
}

func (x *accPlanner) postgres() error {
	o, me := x.o, Quote(Postgres, x.o.Name)
	pass := func() error {
		if err := checkPass(o.Pass); err != nil {
			return err
		}
		x.secret = Literal(Postgres, o.Pass)
		return nil
	}
	attrs := func() (string, error) {
		var l []string
		for k := range o.Attrs {
			if !slices.Contains(pgAttrs, k) {
				return "", fmt.Errorf("неизвестный признак %q", clip(k, 40))
			}
		}
		for _, k := range pgAttrs {
			if v, ok := o.Attrs[k]; ok {
				if !v {
					k = "NO" + k
				} else if k == "SUPERUSER" || k == "REPLICATION" || k == "CREATEROLE" || k == "BYPASSRLS" {
					x.warn("%s — право уровня администратора: сайту оно не нужно.", k)
				}
				l = append(l, k)
			}
		}
		if v, ok := o.Limits["conn"]; ok {
			if v == "" || v == "-1" {
				v = "-1"
			} else if _, err := num(v); err != nil {
				return "", err
			}
			l = append(l, "CONNECTION LIMIT "+v)
		}
		if o.Until != "" {
			l = append(l, "VALID UNTIL "+Literal(Postgres, o.Until))
		}
		return strings.Join(l, " "), nil
	}
	switch o.Op {
	case "create":
		at, err := attrs()
		if err != nil {
			return err
		}
		if o.Pass != "" || o.Attrs["LOGIN"] {
			if err := pass(); err != nil {
				return err
			}
			at = strings.TrimSpace(at + " PASSWORD " + x.secret)
		}
		x.add("", "CREATE ROLE ", me, " ", at)
		if o.Preset != "" {
			return x.pgPreset(me)
		}
	case "password":
		if err := pass(); err != nil {
			return err
		}
		x.add("", "ALTER ROLE ", me, " PASSWORD ", x.secret)
	case "attrs":
		at, err := attrs()
		if err != nil || at == "" {
			return err
		}
		x.add("", "ALTER ROLE ", me, " ", at)
	case "lock":
		x.add("", "ALTER ROLE ", me, " NOLOGIN")
		x.warn("Открытые подключения не закроются, новые не пройдут.")
	case "unlock":
		x.add("", "ALTER ROLE ", me, " LOGIN")
	case "rename":
		x.add("", "ALTER ROLE ", me, " RENAME TO ", Quote(Postgres, o.To))
		x.warn("Если пароль хранится в старом виде (MD5), после переименования его надо задать заново.")
	case "member":
		x.add("", "GRANT ", Quote(Postgres, o.To), " TO ", me)
		if o.To == x.m.PGUser {
			return errors.New("членство в этой роли даёт полный доступ к серверу")
		}
	case "unmember":
		x.add("", "REVOKE ", Quote(Postgres, o.To), " FROM ", me)
	case "owner":
		if o.Right.DB == "" {
			return errors.New("выберите базу")
		}
		x.add("", "ALTER DATABASE ", Quote(Postgres, o.Right.DB), " OWNER TO ", me)
		x.warn("Таблицы останутся у прежних владельцев: добавьте набор прав «Сайт».")
	case "drop":
		return x.pgDrop(me)
	case "preset":
		return x.pgPreset(me)
	case "grant", "revoke":
		return x.pgGrant(me)
	default:
		return errors.New("неизвестное действие")
	}
	return nil
}

func (x *accPlanner) pgDrop(me string) error {
	l, err := x.m.strs(x.ctx, Postgres, "postgres", "SELECT DISTINCT d.datname FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid JOIN pg_roles r ON r.oid = s.refobjid WHERE s.refclassid = 'pg_authid'::regclass AND r.rolname = $1 ORDER BY 1", x.o.Name)
	if err != nil {
		return err
	}
	heir := strOr(x.o.To, x.m.PGUser)
	if heir == x.o.Name {
		return errors.New("выберите другого наследника")
	}
	for _, r := range l {
		x.add(r[0], "REASSIGN OWNED BY ", me, " TO ", Quote(Postgres, heir))
		x.add(r[0], "DROP OWNED BY ", me)
	}
	for _, d := range x.a.DBs {
		x.add("", "ALTER DATABASE ", Quote(Postgres, d), " OWNER TO ", Quote(Postgres, heir))
	}
	x.add("", "DROP OWNED BY ", me)
	x.add("", "DROP ROLE ", me)
	if len(l) > 0 || len(x.a.DBs) > 0 {
		x.warn("Его таблицы и базы перейдут к %s, выданные ему права исчезнут. Данные не пострадают.", heir)
	}
	return nil
}

// owners — кто создаёт таблицы в базе: для них настраиваются права на будущие таблицы.
func (x *accPlanner) schemas(db string) (schemas []string, owners map[string][]string, err error) {
	l, err := x.m.strs(x.ctx, Postgres, db, `SELECT n.nspname, COALESCE((SELECT string_agg(DISTINCT pg_get_userbyid(o), E'\x01') FROM (SELECT relowner o FROM pg_class WHERE relnamespace = n.oid UNION SELECT datdba FROM pg_database WHERE datname = current_database()) q), '') FROM pg_namespace n WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' ORDER BY 1`)
	owners = map[string][]string{}
	for _, r := range l {
		schemas = append(schemas, r[0])
		owners[r[0]] = split1(r[1])
	}
	return
}

func (x *accPlanner) pgPreset(me string) error {
	db := x.o.Right.DB
	if db == "" {
		return errors.New("выберите базу")
	}
	all, owners, err := x.schemas(db)
	if err != nil {
		return err
	}
	if s := x.o.Right.Schema; s != "" {
		all = []string{s}
	}
	var dbp, sp, tp, qp, fp string
	switch x.o.Preset {
	case "site", "all":
		dbp, sp, tp, qp, fp = "CONNECT, TEMPORARY", "USAGE, CREATE", "ALL", "ALL", "EXECUTE"
		if x.o.Preset == "all" {
			dbp = "ALL"
		}
	case "read":
		dbp, sp, tp, qp = "CONNECT", "USAGE", "SELECT", "SELECT"
	default:
		return errors.New("неизвестный набор прав")
	}
	x.add("", "GRANT ", dbp, " ON DATABASE ", Quote(Postgres, db), " TO ", me)
	for _, s := range all {
		in := " IN SCHEMA " + Quote(Postgres, s)
		x.add(db, "GRANT ", sp, " ON SCHEMA ", Quote(Postgres, s), " TO ", me)
		x.add(db, "GRANT ", tp, " ON ALL TABLES", in, " TO ", me)
		x.add(db, "GRANT ", qp, " ON ALL SEQUENCES", in, " TO ", me)
		if fp != "" {
			x.add(db, "GRANT ", fp, " ON ALL FUNCTIONS", in, " TO ", me)
		}
		for _, w := range owners[s] {
			if w == x.o.Name {
				continue
			}
			for _, k := range [][2]string{{tp, "TABLES"}, {qp, "SEQUENCES"}} {
				x.add(db, "ALTER DEFAULT PRIVILEGES FOR ROLE ", Quote(Postgres, w), in, " GRANT ", k[0], " ON ", k[1], " TO ", me)
			}
		}
	}
	return nil
}

func (x *accPlanner) pgGrant(me string) error {
	r, off := x.o.Right, x.o.Op == "revoke"
	if r.DB == "" {
		return errors.New("выберите базу")
	}
	level := r.Level
	if level == "future" {
		level = "table"
	}
	for _, p := range r.Privs {
		if !slices.Contains(pgPrivs[level], p) {
			return fmt.Errorf("право %q здесь не выдаётся", clip(p, 40))
		}
	}
	db, on := r.DB, ""
	switch r.Level {
	case "db":
		db, on = "", "DATABASE "+Quote(Postgres, r.DB)
	case "schema":
		on = "SCHEMA " + Quote(Postgres, r.Schema)
	case "table":
		if on = "ALL TABLES IN SCHEMA " + Quote(Postgres, r.Schema); r.Table != "" {
			on = "TABLE " + Quote(Postgres, r.Schema) + "." + Quote(Postgres, r.Table)
		}
	case "future":
		x.o.Future = true
	default:
		return errors.New("неизвестный уровень прав")
	}
	if r.Level != "db" && r.Schema == "" {
		return errors.New("выберите схему")
	}
	set := func(on, pre string) {
		x.add(db, pre, "REVOKE ALL ON ", on, " FROM ", me)
		if !off && len(r.Privs) > 0 {
			x.add(db, pre, "GRANT ", strings.Join(r.Privs, ", "), " ON ", on, " TO ", me, map[bool]string{true: " WITH GRANT OPTION"}[r.Grant])
		}
	}
	if on != "" {
		set(on, "")
		if r.Level == "table" && !off && slices.Contains(r.Privs, "INSERT") {
			x.warn("Для вставки в таблицы с автоматическим номером нужны права и на последовательности: их даёт набор «Сайт».")
		}
	}
	if x.o.Future && r.Table == "" && level == "table" || r.Level == "future" {
		_, owners, err := x.schemas(r.DB)
		if err != nil {
			return err
		}
		for _, w := range owners[r.Schema] {
			if w != x.o.Name {
				set("TABLES", "ALTER DEFAULT PRIVILEGES FOR ROLE "+Quote(Postgres, w)+" IN SCHEMA "+Quote(Postgres, r.Schema)+" ")
			}
		}
	}
	return nil
}
