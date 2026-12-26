package dbx

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Изменение структуры: намерение превращается в план (SQL и предупреждения), затем выполняется тот же план.

// DDL — одно намерение. Какие поля нужны, зависит от Op.
type DDL struct {
	Op string `json:"op"`
	Ref
	Type    string            `json:"type"` // вид объекта: table, view, matview, foreign, procedure, function, event, sequence, trigger
	ID      string            `json:"id"`
	Columns []*Column         `json:"columns"`
	Primary *[]string         `json:"primary"`
	Changes []ColChange       `json:"changes"`
	Index   *Index            `json:"index"`
	FK      *ForeignKey       `json:"fk"`
	Item    string            `json:"item"` // имя индекса, ключа, проверки, триггера
	Expr    string            `json:"expr"`
	To      Ref               `json:"to"`
	Data    bool              `json:"data"`
	Cascade bool              `json:"cascade"`
	Online  bool              `json:"online"`  // индекс PostgreSQL без блокировки записи
	Rebuild bool              `json:"rebuild"` // разрешено перестроить таблицу MySQL с блокировкой записи
	Set     map[string]string `json:"set"`
	Values  []string          `json:"values"`
	SQL     string            `json:"sql"`
}

type ColChange struct {
	Old   string  `json:"old"` // пусто: новый столбец
	Drop  bool    `json:"drop"`
	Col   *Column `json:"col"`
	After *string `json:"after"` // MySQL: пусто — первым, имя — после столбца, null — на прежнем месте
}

// Plan — что будет выполнено.
type Plan struct {
	SQL   []string `json:"sql"`
	Warn  []string `json:"warn"`
	Print string   `json:"print"` // отпечаток плана и структуры
	Raw   bool     `json:"raw"`   // есть код или выражение, набранные человеком: нужен пароль
	Size  int64    `json:"size"`  // размер таблицы, чтобы предложить копию
	notx  bool     // PostgreSQL: команду нельзя выполнить в транзакции
	big   bool     // MySQL: таблица большая, перестройка только с согласия
	mode  string   // sql_mode, с которым создаётся процедура
	old   string   // прежнее определение: возвращается, если новое не создалось
	line  int
}

var (
	ErrStale   = errors.New("структура успела измениться: посмотрите план ещё раз")
	ErrRebuild = errors.New("это изменение перестроит таблицу целиком: запись в неё будет остановлена до конца работы")
)

// PartialError: в MySQL команды фиксируются по одной, часть уже выполнена.
type PartialError struct {
	Done int
	SQL  string
	Err  error
}

func (e *PartialError) Error() string { return e.Err.Error() }
func (e *PartialError) Unwrap() error { return e.Err }

const bigTable = 100_000

var (
	typeRe  = regexp.MustCompile(`^[\p{L}_"][\p{L}\p{N}_ ."]*(\((?:[^()';]|'(?:[^']|'')*')*\))?[\p{L}\p{N}_ .\[\]]*$`)
	wordRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	extraRe = regexp.MustCompile(`(?i)^(on update (current_timestamp|now)(\(\d?\))?)?\s*(invisible)?$`)
)

// part проверяет выражение, которое встаёт внутрь команды: одно, без запятых на верхнем уровне.
func part(engine, what, s string) error {
	if err := checkExpr(engine, s); err != nil {
		return fmt.Errorf("%s: %w", what, errors.New(strings.NewReplacer("в условии ", "", "условие", "выражение").Replace(err.Error())))
	}
	b, depth := []byte(s), 0
	for i := 0; i < len(b); {
		t := lex(engine, b, i)
		i = t.end
		if t.kind == tkComment || t.kind == tkHint {
			return fmt.Errorf("%s: комментарии здесь недопустимы", what)
		}
		switch string(b[t.start:t.end]) {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		case ",":
			if depth == 0 {
				return fmt.Errorf("%s: лишняя запятая", what)
			}
		}
	}
	return nil
}

func checkNew(what, name string) error {
	if name == "" || len([]rune(name)) > 64 || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) || strings.TrimSpace(name) != name {
		return fmt.Errorf("%s: имя от 1 до 64 знаков, без пробелов по краям", what)
	}
	return nil
}

var myPlainDefault = regexp.MustCompile(`(?i)^(null|current_timestamp|now|localtime|localtimestamp)?(\(\d?\))?$`)

// colSQL — определение столбца без имени.
func colSQL(engine string, maria bool, c *Column) (string, error) {
	if err := checkNew("столбец", c.Name); err != nil {
		return "", err
	}
	what := "столбец " + c.Name
	c.Type = strings.TrimSpace(c.Type)
	if !typeRe.MatchString(c.Type) || strings.Count(c.Type, `"`)%2 != 0 {
		return "", fmt.Errorf("%s: непонятный тип %q", what, c.Type)
	}
	var sb strings.Builder
	sb.WriteString(c.Type)
	if c.Collation != "" {
		if engine == MySQL {
			if !wordRe.MatchString(c.Collation) {
				return "", fmt.Errorf("%s: непонятное сопоставление", what)
			}
			sb.WriteString(" COLLATE " + c.Collation)
		} else {
			sb.WriteString(" COLLATE " + Quote(engine, c.Collation))
		}
	}
	if c.Generated != "" {
		if err := part(engine, what, c.Generated); err != nil {
			return "", err
		}
		kind := " STORED"
		if engine == MySQL && !c.Stored {
			kind = " VIRTUAL"
		}
		sb.WriteString(" GENERATED ALWAYS AS (" + c.Generated + ")" + kind)
	}
	if !c.Null && !(c.Generated != "" && maria) {
		sb.WriteString(" NOT NULL")
	} else if engine == MySQL && c.Generated == "" {
		sb.WriteString(" NULL") // иначе TIMESTAMP станет NOT NULL сам
	}
	if c.Generated == "" && c.Default != nil && !(c.Auto && engine == Postgres && c.Extra != "") {
		if err := part(engine, what+", значение по умолчанию", *c.Default); err != nil {
			return "", err
		}
		d := strings.TrimSpace(*c.Default)
		if engine == MySQL && !maria && !myLiteral(d) {
			d = "(" + d + ")"
		}
		sb.WriteString(" DEFAULT " + d)
	}
	if engine == Postgres {
		if c.Auto && (c.Default == nil || c.Extra != "") {
			k := "BY DEFAULT"
			if strings.Contains(c.Extra, "ALWAYS") {
				k = "ALWAYS"
			}
			sb.WriteString(" GENERATED " + k + " AS IDENTITY")
		}
		return sb.String(), nil
	}
	if x := strings.TrimSpace(c.Extra); x != "" {
		if !extraRe.MatchString(x) {
			return "", fmt.Errorf("%s: свойство %q меняйте через SQL", what, x)
		}
		sb.WriteString(" " + x)
	}
	if c.Auto {
		sb.WriteString(" AUTO_INCREMENT")
	}
	if c.Comment != "" {
		sb.WriteString(" COMMENT " + Literal(engine, c.Comment))
	}
	if c.Check != "" {
		if err := part(engine, what, c.Check); err != nil {
			return "", err
		}
		sb.WriteString(" CHECK (" + c.Check + ")")
	}
	return sb.String(), nil
}

// myLiteral: MySQL 8 требует скобок вокруг любого выражения, кроме литералов и CURRENT_TIMESTAMP.
func myLiteral(d string) bool {
	if myPlainDefault.MatchString(d) || numRe.MatchString(d) || strings.EqualFold(d, "true") || strings.EqualFold(d, "false") {
		return true
	}
	t := lex(MySQL, []byte(d), 0)
	return t.kind == tkString && t.end == len(d)
}

func names(engine string, l []string) string {
	q := make([]string, len(l))
	for i, n := range l {
		q[i] = Quote(engine, n)
	}
	return strings.Join(q, ", ")
}

func sameDefault(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func sameCol(a, b *Column) bool {
	return a.Type == b.Type && a.Null == b.Null && sameDefault(a.Default, b.Default) && a.Auto == b.Auto && a.Generated == b.Generated && a.Stored == b.Stored && strings.EqualFold(a.Extra, b.Extra) && a.Collation == b.Collation && a.Comment == b.Comment && a.Check == b.Check
}

type planner struct {
	m      *Manager
	ctx    context.Context
	engine string
	maria  bool
	d      *DDL
	t      *Table
	p      *Plan
}

func (x *planner) add(s ...string)         { x.p.SQL = append(x.p.SQL, strings.Join(s, "")) }
func (x *planner) warn(f string, a ...any) { x.p.Warn = append(x.p.Warn, fmt.Sprintf(f, a...)) }
func (x *planner) q(n string) string       { return Quote(x.engine, n) }
func (x *planner) lit(s string) string     { return Literal(x.engine, s) }
func (x *planner) pg() bool                { return x.engine == Postgres }
func (x *planner) table() string           { return x.d.Ref.sql(x.engine) }

// ask считает строки для предупреждения; если не успевает, предупреждения не будет.
func (x *planner) ask(q string) int64 {
	ctx, cancel := context.WithTimeout(x.ctx, 3*time.Second)
	defer cancel()
	rows, err := x.m.strs(ctx, x.engine, x.d.DB, q)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return atoi(rows[0][0])
}

// PlanDDL строит план, ничего не меняя.
func (m *Manager) PlanDDL(ctx context.Context, engine string, d DDL) (*Plan, error) {
	if err := m.checkEngine(engine); err != nil {
		return nil, err
	}
	if strings.ContainsRune(d.DB+d.Schema+d.Name+d.Item+d.To.DB+d.To.Schema+d.To.Name, 0) {
		return nil, errors.New("недопустимое имя")
	}
	if d.DB == "" {
		return nil, errors.New("не указана база")
	}
	x := &planner{m: m, ctx: ctx, engine: engine, d: &d, p: &Plan{SQL: []string{}, Warn: []string{}, line: 1}}
	if engine == MySQL {
		var err error
		if x.maria, err = m.isMaria(ctx); err != nil {
			return nil, err
		}
	}
	run := map[string]func() error{
		"create": x.create, "alter": x.alter, "index_add": x.indexAdd, "index_drop": x.indexDrop, "fk_add": x.fkAdd, "fk_drop": x.fkDrop,
		"check_add": x.checkAdd, "check_drop": x.checkDrop, "rename": x.rename, "move": x.move, "copy": x.copy, "options": x.options,
		"truncate": x.truncate, "drop": x.drop, "maint": x.maint, "refresh": x.refresh, "toggle": x.toggle, "code": x.code,
		"schema_create": x.schemaCreate, "schema_rename": x.schemaRename, "sequence": x.sequence, "enum": x.enum, "extension": x.extension, "db_options": x.dbOptions,
	}[d.Op]
	if run == nil {
		return nil, fmt.Errorf("неизвестное действие %q", d.Op)
	}
	switch d.Op {
	case "alter", "index_add", "index_drop", "fk_add", "fk_drop", "check_add", "check_drop", "copy", "options", "truncate", "maint":
		var err error
		if x.t, err = m.Table(ctx, engine, d.Ref); err != nil {
			return nil, err
		}
		x.p.big = engine == MySQL && x.t.Rows > bigTable
	case "create", "rename", "move", "drop", "refresh", "toggle":
		if err := d.Ref.check(engine); err != nil && d.Type != "schema" {
			return nil, err
		}
	}
	if err := run(); err != nil {
		return nil, err
	}
	if x.t != nil {
		x.p.Size = x.t.Data + x.t.Index
	}
	if len(x.p.SQL) == 0 {
		return nil, errors.New("менять нечего")
	}
	h := sha256.New()
	_ = json.NewEncoder(h).Encode(x.p.SQL)
	if x.t != nil {
		t := *x.t
		t.Rows, t.Data, t.Index, t.Created, t.Def = 0, 0, 0, "", ""
		t.Indexes = slices.Clone(t.Indexes)
		for i := range t.Indexes {
			t.Indexes[i].Size = 0
		}
		_ = json.NewEncoder(h).Encode(t)
	}
	x.p.Print = hex.EncodeToString(h.Sum(nil))
	return x.p, nil
}

// ---------- таблицы и столбцы ----------

func (x *planner) create() error {
	d := x.d
	if err := checkNew("таблица", d.Name); err != nil {
		return err
	}
	if len(d.Columns) == 0 {
		return errors.New("добавьте хотя бы один столбец")
	}
	var l, after []string
	seen := map[string]bool{}
	for _, c := range d.Columns {
		def, err := colSQL(x.engine, x.maria, c)
		if err != nil {
			return err
		}
		x.own(nil, c)
		if k := strings.ToLower(c.Name); seen[k] {
			return fmt.Errorf("столбец %s указан дважды", c.Name)
		} else {
			seen[k] = true
		}
		l = append(l, "  "+x.q(c.Name)+" "+def)
		if x.pg() && c.Comment != "" {
			after = append(after, "COMMENT ON COLUMN "+x.table()+"."+x.q(c.Name)+" IS "+x.lit(c.Comment))
		}
	}
	if d.Primary != nil && len(*d.Primary) > 0 {
		for _, n := range *d.Primary {
			if !seen[strings.ToLower(n)] {
				return fmt.Errorf("нет столбца %q", n)
			}
		}
		l = append(l, "  PRIMARY KEY ("+names(x.engine, *d.Primary)+")")
	} else {
		x.warn("У таблицы не будет первичного ключа: строки в ней сложнее найти и править.")
	}
	tail, err := x.tableOptions()
	if err != nil {
		return err
	}
	x.add("CREATE TABLE ", x.table(), " (\n", strings.Join(l, ",\n"), "\n)", tail)
	if x.pg() && d.Set["comment"] != "" {
		x.add("COMMENT ON TABLE ", x.table(), " IS ", x.lit(d.Set["comment"]))
	}
	x.p.SQL = append(x.p.SQL, after...)
	return nil
}

// tableOptions — свойства таблицы MySQL.
func (x *planner) tableOptions() (string, error) {
	if x.pg() {
		return "", nil
	}
	s := ""
	if v := x.d.Set["engine"]; v != "" {
		if !wordRe.MatchString(v) {
			return "", errors.New("непонятный движок")
		}
		s += " ENGINE=" + v
	}
	if v := x.d.Set["collation"]; v != "" {
		if !wordRe.MatchString(v) {
			return "", errors.New("непонятное сопоставление")
		}
		s += " COLLATE=" + v
	}
	if v, ok := x.d.Set["comment"]; ok && (v != "" || x.d.Op != "create") {
		s += " COMMENT=" + x.lit(v)
	}
	if v := x.d.Set["auto_increment"]; v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err != nil || n == 0 {
			return "", errors.New("следующий номер — целое число от 1")
		}
		s += " AUTO_INCREMENT=" + v
	}
	return s, nil
}

// own отмечает план, если в столбце есть выражение, которого не было: оно выполнится на сервере, как и любой SQL.
func (x *planner) own(old, c *Column) {
	if c.Generated != "" && (old == nil || old.Generated != c.Generated) || c.Check != "" && (old == nil || old.Check != c.Check) {
		x.p.Raw = true
	}
	if c.Default != nil && (old == nil || !sameDefault(old.Default, c.Default)) && !plainDefault(x.engine, *c.Default) {
		x.p.Raw = true
	}
}

var safeDefault = regexp.MustCompile(`(?i)^(null|true|false|current_date|current_time|((current_timestamp|localtimestamp|now|uuid|gen_random_uuid|clock_timestamp|curdate|unix_timestamp)(\(\d?\))?))$`)

func plainDefault(engine, d string) bool {
	d = strings.TrimSpace(d)
	if numRe.MatchString(d) || safeDefault.MatchString(d) {
		return true
	}
	t := lex(engine, []byte(d), 0)
	return t.kind == tkString && t.end == len(d)
}

func (x *planner) alter() error {
	if x.t.Type != "table" && x.t.Type != "foreign" {
		return errors.New("столбцы можно менять только у таблицы")
	}
	by := colMap(x.t.Columns)
	var parts, after, renames []string
	key := func(n string) string {
		if x.pg() {
			return n
		}
		return strings.ToLower(n)
	}
	have := map[string]bool{}
	for _, c := range x.t.Columns {
		have[key(c.Name)] = true
	}
	for _, ch := range x.d.Changes {
		if ch.Old != "" {
			delete(have, key(ch.Old))
		}
	}
	pkNow := []string{}
	for _, i := range x.t.Indexes {
		if i.Primary {
			for _, c := range i.Cols {
				pkNow = append(pkNow, c.Name)
			}
		}
	}
	for _, ch := range x.d.Changes {
		old := by[ch.Old]
		if ch.Old != "" && old == nil {
			return fmt.Errorf("столбца %s уже нет", ch.Old)
		}
		if ch.Drop {
			if old == nil {
				return errors.New("не указан столбец")
			}
			s := "DROP COLUMN " + x.q(ch.Old)
			if x.pg() && x.d.Cascade {
				s += " CASCADE"
			}
			parts = append(parts, s)
			if x.t.Rows != 0 {
				x.warn("Столбец %s будет удалён вместе с данными. Вернуть их можно только из копии.", ch.Old)
			}
			for _, i := range x.t.Indexes {
				for _, c := range i.Cols {
					if c.Name == ch.Old && len(i.Cols) > 1 {
						x.warn("Столбец %s входит в индекс %s.", ch.Old, i.Name)
					}
				}
			}
			continue
		}
		c := ch.Col
		if c == nil {
			return errors.New("не указан столбец")
		}
		if err := checkNew("столбец", c.Name); err != nil {
			return err
		}
		if have[key(c.Name)] {
			return fmt.Errorf("столбец %s уже есть", c.Name)
		}
		have[key(c.Name)] = true
		if old != nil && c.Name != old.Name && !x.pg() { // выражения внутри столбца ссылаются на его имя
			c.Check = strings.ReplaceAll(c.Check, x.q(old.Name), x.q(c.Name))
		}
		def, err := colSQL(x.engine, x.maria, c)
		if err != nil {
			return err
		}
		x.own(old, c)
		if old == nil {
			s := "ADD COLUMN " + x.q(c.Name) + " " + def
			if ch.After != nil && !x.pg() {
				if *ch.After == "" {
					s += " FIRST"
				} else {
					s += " AFTER " + x.q(*ch.After)
				}
			}
			parts = append(parts, s)
			if x.pg() && c.Comment != "" {
				after = append(after, "COMMENT ON COLUMN "+x.table()+"."+x.q(c.Name)+" IS "+x.lit(c.Comment))
			}
			if !c.Null && c.Default == nil && !c.Auto && c.Generated == "" && x.t.Rows != 0 {
				if x.pg() {
					x.warn("В таблице есть строки, а у столбца %s нет ни NULL, ни значения по умолчанию: команда завершится ошибкой.", c.Name)
				} else {
					x.warn("У столбца %s нет значения по умолчанию: в существующих строках будет пустая строка или ноль.", c.Name)
				}
			}
			continue
		}
		x.risks(old, c)
		if x.pg() {
			p, a, err := x.pgColumn(old, c)
			if err != nil {
				return err
			}
			parts, after = append(parts, p...), append(after, a...)
			if c.Name != old.Name {
				renames = append(renames, "ALTER TABLE "+x.table()+" RENAME COLUMN "+x.q(old.Name)+" TO "+x.q(c.Name))
			}
			continue
		}
		b := *old
		if c.Name != old.Name {
			b.Check = strings.ReplaceAll(b.Check, x.q(old.Name), x.q(c.Name))
		}
		if sameCol(&b, c) && ch.After == nil {
			if c.Name != old.Name {
				parts = append(parts, "RENAME COLUMN "+x.q(old.Name)+" TO "+x.q(c.Name))
			}
			continue
		}
		if old.exotic != "" {
			return fmt.Errorf("столбец %s: у него есть свойство %s, меняйте через SQL", old.Name, old.exotic)
		}
		s := "CHANGE COLUMN " + x.q(old.Name) + " " + x.q(c.Name) + " " + def
		if c.Name == old.Name {
			s = "MODIFY COLUMN " + x.q(c.Name) + " " + def
		}
		if ch.After != nil {
			if *ch.After == "" {
				s += " FIRST"
			} else {
				s += " AFTER " + x.q(*ch.After)
			}
		}
		parts = append(parts, s)
	}
	if pk := x.d.Primary; pk != nil {
		final := map[string]bool{}
		for n := range have {
			final[n] = true
		}
		for _, n := range *pk {
			if !final[key(n)] {
				return fmt.Errorf("нет столбца %q", n)
			}
		}
		if !slices.Equal(pkNow, *pk) {
			if len(pkNow) > 0 {
				if x.pg() {
					for _, i := range x.t.Indexes {
						if i.Primary {
							parts = append(parts, "DROP CONSTRAINT "+x.q(i.Name))
						}
					}
				} else {
					parts = append(parts, "DROP PRIMARY KEY")
				}
			}
			if len(*pk) > 0 {
				s := "ADD PRIMARY KEY (" + names(x.engine, *pk) + ")"
				if x.pg() && len(renames) > 0 { // новые имена появятся только после RENAME
					after = append([]string{"ALTER TABLE " + x.table() + " " + s}, after...)
				} else {
					parts = append(parts, s)
				}
				x.dupes(*pk, "Первичный ключ")
			}
		}
	}
	if len(parts) > 0 {
		x.add("ALTER TABLE ", x.table(), "\n  ", strings.Join(parts, ",\n  "))
		if x.t.Rows > bigTable {
			if x.pg() {
				x.warn("В таблице около %d строк. Изменение типа перестраивает её целиком, и на это время она недоступна.", x.t.Rows)
			} else {
				x.warn("В таблице около %d строк. Панель сначала попробует изменить её без перестройки, а если сервер не умеет — спросит ещё раз.", x.t.Rows)
			}
		}
	}
	x.p.SQL = append(append(x.p.SQL, renames...), after...)
	return nil
}

func (x *planner) pgColumn(old, c *Column) (parts, after []string, err error) {
	col := "ALTER COLUMN " + x.q(old.Name)
	if (old.Generated != "" || c.Generated != "") && (old.Generated != c.Generated || old.Type != c.Type) {
		return nil, nil, fmt.Errorf("столбец %s: выражение вычисляемого столбца нельзя изменить, удалите и создайте его заново", old.Name)
	}
	typeChanged := old.Type != c.Type || old.Collation != c.Collation
	def := !sameDefault(old.Default, c.Default)
	identity := old.Extra != "" && old.Auto
	wantIdentity := c.Auto && (c.Default == nil || c.Extra != "")
	if identity && !wantIdentity {
		parts = append(parts, col+" DROP IDENTITY")
	}
	if old.Default != nil && (def || typeChanged) && !identity {
		parts = append(parts, col+" DROP DEFAULT") // прежнее значение может не приводиться к новому типу
	}
	if typeChanged {
		s := col + " TYPE " + c.Type
		if c.Collation != "" {
			s += " COLLATE " + x.q(c.Collation)
		}
		parts = append(parts, s+" USING "+x.q(old.Name)+"::"+c.Type)
	}
	if old.Null && !c.Null {
		parts = append(parts, col+" SET NOT NULL")
	}
	if !old.Null && c.Null {
		parts = append(parts, col+" DROP NOT NULL")
	}
	if c.Default != nil && !wantIdentity && (def || typeChanged) {
		parts = append(parts, col+" SET DEFAULT "+strings.TrimSpace(*c.Default))
	}
	if wantIdentity && !identity {
		k := "BY DEFAULT"
		if strings.Contains(c.Extra, "ALWAYS") {
			k = "ALWAYS"
		}
		parts = append(parts, col+" ADD GENERATED "+k+" AS IDENTITY")
		after = append(after, fmt.Sprintf("SELECT setval(pg_get_serial_sequence(%s, %s), COALESCE(MAX(%s), 0) + 1, false) FROM %s", x.lit(x.table()), x.lit(c.Name), x.q(c.Name), x.table()))
	}
	if old.Comment != c.Comment {
		v := "NULL"
		if c.Comment != "" {
			v = x.lit(c.Comment)
		}
		after = append(after, "COMMENT ON COLUMN "+x.table()+"."+x.q(c.Name)+" IS "+v)
	}
	return parts, after, nil
}

var lenRe = regexp.MustCompile(`(?i)^(?:var)?char(?:acter)?(?: varying)?\((\d+)\)`)

// risks смотрит на сами данные: поместятся ли они.
func (x *planner) risks(old, c *Column) {
	n := x.q(old.Name)
	if old.Null && !c.Null {
		if k := x.ask("SELECT COUNT(*) FROM " + x.table() + " WHERE " + n + " IS NULL"); k > 0 {
			x.warn("В столбце %s есть NULL (строк: %d): команда завершится ошибкой, пока они не заполнены.", old.Name, k)
		}
	}
	if old.Type == c.Type {
		return
	}
	if m := lenRe.FindStringSubmatch(c.Type); m != nil && old.Kind == kText {
		if k := x.ask("SELECT COUNT(*) FROM " + x.table() + " WHERE CHAR_LENGTH(" + n + ") > " + m[1]); k > 0 {
			if x.pg() {
				x.warn("Столбец %s: в %d строках текст длиннее %s знаков, лишнее будет отрезано.", old.Name, k, m[1])
			} else {
				x.warn("Столбец %s: в %d строках текст длиннее %s знаков. Команда завершится ошибкой, данные не пострадают.", old.Name, k, m[1])
			}
		}
		return
	}
	if x.t.Rows == 0 {
		return
	}
	x.warn("Столбец %s: %s → %s. Значения, которые не подходят новому типу, помешают команде; у дробных чисел лишние знаки округлятся.", old.Name, old.Type, c.Type)
}

func (x *planner) dupes(cols []string, what string) {
	l := names(x.engine, cols)
	not := make([]string, len(cols))
	for i, c := range cols {
		not[i] = x.q(c) + " IS NOT NULL"
	}
	for _, c := range cols {
		if colMap(x.t.Columns)[c] == nil {
			return
		}
	}
	if k := x.ask("SELECT COUNT(*) FROM (SELECT 1 FROM " + x.table() + " WHERE " + strings.Join(not, " AND ") + " GROUP BY " + l + " HAVING COUNT(*) > 1 LIMIT 1000) x"); k > 0 {
		x.warn("%s: есть повторяющиеся значения (групп: %d). Команда завершится ошибкой, пока они не убраны.", what, k)
	}
}

// ---------- индексы и ограничения ----------

func (x *planner) indexAdd() error {
	i := x.d.Index
	if i == nil || len(i.Cols) == 0 {
		return errors.New("выберите столбцы индекса")
	}
	by := colMap(x.t.Columns)
	var l, plain []string
	for _, c := range i.Cols {
		s := x.q(c.Name)
		if c.Expr {
			if err := part(x.engine, "выражение индекса", c.Name); err != nil {
				return err
			}
			s = "(" + c.Name + ")"
			x.p.Raw = true
		} else {
			if by[c.Name] == nil {
				return fmt.Errorf("нет столбца %q", c.Name)
			}
			plain = append(plain, c.Name)
			if c.Len > 0 && !x.pg() {
				s += "(" + strconv.FormatInt(c.Len, 10) + ")"
			}
		}
		if c.Ops != "" && x.pg() {
			if !wordRe.MatchString(c.Ops) {
				return errors.New("непонятный класс операторов")
			}
			s += " " + c.Ops
		}
		if c.Desc {
			s += " DESC"
		}
		l = append(l, s)
	}
	if i.Name == "" {
		i.Name = clipBytes(strings.Join(append([]string{x.d.Name}, plain...), "_"), 58) + "_idx"
	}
	if err := checkNew("индекс", i.Name); err != nil {
		return err
	}
	method := strings.ToLower(i.Method)
	if i.Unique && len(plain) == len(i.Cols) && i.Where == "" {
		x.dupes(plain, "Уникальный индекс")
	}
	if i.Where != "" {
		if !x.pg() {
			return errors.New("в MySQL индексов с условием нет")
		}
		x.p.Raw = true
		if err := part(x.engine, "условие индекса", i.Where); err != nil {
			return err
		}
	}
	if x.pg() {
		s := "CREATE INDEX "
		if i.Unique {
			s = "CREATE UNIQUE INDEX "
		}
		if x.d.Online {
			s += "CONCURRENTLY "
			x.p.notx = true
		} else if x.t.Rows > bigTable {
			x.warn("Пока строится индекс, запись в таблицу остановлена. На большой таблице выбирайте «Не останавливать запись».")
		}
		if method == "" {
			method = "btree"
		}
		if !wordRe.MatchString(method) {
			return errors.New("непонятный вид индекса")
		}
		s += x.q(i.Name) + " ON " + x.table() + " USING " + method + " (" + strings.Join(l, ", ") + ")"
		if i.Where != "" {
			s += " WHERE " + i.Where
		}
		x.add(s)
		return nil
	}
	kind := "INDEX "
	switch {
	case method == "fulltext":
		kind = "FULLTEXT INDEX "
	case method == "spatial":
		kind = "SPATIAL INDEX "
	case i.Unique:
		kind = "UNIQUE INDEX "
	}
	s := "ALTER TABLE " + x.table() + " ADD " + kind + x.q(i.Name) + " (" + strings.Join(l, ", ") + ")"
	if method == "btree" || method == "hash" {
		s += " USING " + strings.ToUpper(method)
	}
	x.add(s)
	return nil
}

func clipBytes(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}

func (x *planner) indexDrop() error {
	for _, i := range x.t.Indexes {
		if i.Name != x.d.Item {
			continue
		}
		if !x.pg() {
			if i.Primary {
				x.add("ALTER TABLE ", x.table(), " DROP PRIMARY KEY")
			} else {
				x.add("ALTER TABLE ", x.table(), " DROP INDEX ", x.q(i.Name))
			}
			x.keyLost(i)
			return nil
		}
		rows, err := x.m.strs(x.ctx, Postgres, x.d.DB, "SELECT k.conname FROM pg_constraint k JOIN pg_class i ON i.oid = k.conindid JOIN pg_namespace n ON n.oid = i.relnamespace WHERE k.contype IN ('p','u','x') AND n.nspname = $1 AND i.relname = $2", x.d.Schema, i.Name)
		if err != nil {
			return err
		}
		x.keyLost(i)
		if len(rows) > 0 {
			x.add("ALTER TABLE ", x.table(), " DROP CONSTRAINT ", x.q(rows[0][0]))
			return nil
		}
		s := "DROP INDEX "
		if x.d.Online {
			s += "CONCURRENTLY "
			x.p.notx = true
		}
		x.add(s, x.q(x.d.Schema), ".", x.q(i.Name))
		return nil
	}
	return fmt.Errorf("индекса %s уже нет", x.d.Item)
}

func (x *planner) keyLost(i Index) {
	if i.Primary {
		x.warn("Без первичного ключа строки труднее найти и править.")
	} else if i.Unique {
		x.warn("После удаления сервер перестанет следить, чтобы значения не повторялись.")
	}
}

var rules = map[string]bool{"": true, "NO ACTION": true, "RESTRICT": true, "CASCADE": true, "SET NULL": true, "SET DEFAULT": true}

func (x *planner) fkAdd() error {
	f := x.d.FK
	if f == nil || len(f.Cols) == 0 || len(f.Cols) != len(f.RefCols) {
		return errors.New("выберите столбцы и то, на что они ссылаются")
	}
	if !rules[f.OnDelete] || !rules[f.OnUpdate] {
		return errors.New("непонятное действие внешнего ключа")
	}
	f.Ref.DB = strOr(f.Ref.DB, x.d.DB)
	if x.pg() {
		f.Ref.DB = x.d.DB
		f.Ref.Schema = strOr(f.Ref.Schema, x.d.Schema)
	}
	r, err := x.m.Table(x.ctx, x.engine, f.Ref)
	if err != nil {
		return err
	}
	a, b := colMap(x.t.Columns), colMap(r.Columns)
	for i, n := range f.Cols {
		p, q := a[n], b[f.RefCols[i]]
		if p == nil || q == nil {
			return fmt.Errorf("нет столбца %q или %q", n, f.RefCols[i])
		}
		if (x.pg() && p.base != q.base || !x.pg() && !sameFKType(p, q)) && !(x.pg() && p.Kind == q.Kind) {
			x.warn("Типы не совпадают: %s — %s, %s — %s. Сервер может отказать.", n, p.Type, f.RefCols[i], q.Type)
		}
		if f.OnDelete == "SET NULL" && !p.Null {
			return fmt.Errorf("столбец %s не допускает NULL, поэтому SET NULL невозможен", n)
		}
	}
	lead := false
	for _, i := range r.Indexes {
		ok := len(i.Cols) >= len(f.RefCols)
		for k := 0; ok && k < len(f.RefCols); k++ {
			ok = i.Cols[k].Name == f.RefCols[k]
		}
		lead = lead || ok && (i.Unique || !x.pg())
	}
	if !lead {
		x.warn("В таблице %s нет подходящего уникального индекса на %s: сервер откажет.", f.Ref.Name, strings.Join(f.RefCols, ", "))
	}
	on, not := make([]string, len(f.Cols)), make([]string, len(f.Cols))
	for i := range f.Cols {
		on[i] = "r." + x.q(f.RefCols[i]) + " = t." + x.q(f.Cols[i])
		not[i] = "t." + x.q(f.Cols[i]) + " IS NOT NULL"
	}
	if k := x.ask("SELECT COUNT(*) FROM " + x.table() + " t WHERE " + strings.Join(not, " AND ") + " AND NOT EXISTS (SELECT 1 FROM " + f.Ref.sql(x.engine) + " r WHERE " + strings.Join(on, " AND ") + ")"); k > 0 {
		x.warn("Есть строки, которые ссылаются в никуда (%d): сначала исправьте их, иначе ключ не создастся.", k)
	}
	s := "ALTER TABLE " + x.table() + " ADD "
	if f.Name != "" {
		if err := checkNew("внешний ключ", f.Name); err != nil {
			return err
		}
		s += "CONSTRAINT " + x.q(f.Name) + " "
	}
	s += "FOREIGN KEY (" + names(x.engine, f.Cols) + ") REFERENCES " + f.Ref.sql(x.engine) + " (" + names(x.engine, f.RefCols) + ")"
	if f.OnDelete != "" {
		s += " ON DELETE " + f.OnDelete
	}
	if f.OnUpdate != "" {
		s += " ON UPDATE " + f.OnUpdate
	}
	x.add(s)
	return nil
}

func sameFKType(a, b *Column) bool {
	norm := func(c *Column) string {
		t := strings.ToLower(c.Type)
		if c.Kind == kInt { // ширина int(11) не важна
			return c.base + map[bool]string{true: " unsigned"}[strings.Contains(t, "unsigned")]
		}
		if c.Kind == kText {
			return "text " + c.Collation
		}
		return t
	}
	return norm(a) == norm(b)
}

func (x *planner) fkDrop() error {
	for _, f := range x.t.FKs {
		if f.Name == x.d.Item {
			kind := " DROP FOREIGN KEY "
			if x.pg() {
				kind = " DROP CONSTRAINT "
			}
			x.add("ALTER TABLE ", x.table(), kind, x.q(f.Name))
			return nil
		}
	}
	return fmt.Errorf("ключа %s уже нет", x.d.Item)
}

func (x *planner) checkAdd() error {
	if err := part(x.engine, "проверка", x.d.Expr); err != nil {
		return err
	}
	x.p.Raw = true
	s := "ALTER TABLE " + x.table() + " ADD "
	if x.d.Item != "" {
		if err := checkNew("проверка", x.d.Item); err != nil {
			return err
		}
		s += "CONSTRAINT " + x.q(x.d.Item) + " "
	}
	if k := x.ask("SELECT COUNT(*) FROM " + x.table() + " WHERE NOT (" + x.d.Expr + ")"); k > 0 {
		x.warn("Проверку не проходят строки, которые уже есть (%d): команда завершится ошибкой.", k)
	}
	x.add(s, "CHECK (", x.d.Expr, ")")
	return nil
}

func (x *planner) checkDrop() error {
	kind := " DROP CONSTRAINT "
	if !x.pg() && !x.maria {
		kind = " DROP CHECK "
	}
	for _, c := range x.t.Checks {
		if c.Name == x.d.Item {
			if by := colMap(x.t.Columns)[c.Name]; by != nil && by.Check != "" {
				return fmt.Errorf("проверка записана внутри столбца %s: уберите её в свойствах столбца", c.Name)
			}
			x.add("ALTER TABLE ", x.table(), kind, x.q(c.Name))
			return nil
		}
	}
	return fmt.Errorf("проверки %s уже нет", x.d.Item)
}

// ---------- объект целиком ----------

var pgWord = map[string]string{"table": "TABLE", "foreign": "FOREIGN TABLE", "view": "VIEW", "matview": "MATERIALIZED VIEW", "sequence": "SEQUENCE", "function": "FUNCTION", "procedure": "PROCEDURE", "schema": "SCHEMA", "trigger": "TRIGGER", "event": "EVENT", "enum": "TYPE"}

func (x *planner) rename() error {
	if err := checkNew("новое имя", x.d.To.Name); err != nil {
		return err
	}
	if x.d.To.Name == x.d.Name {
		return errors.New("имя не изменилось")
	}
	x.warn("Программы и сайты, которые обращаются по старому имени, перестанут работать.")
	switch x.d.Type {
	case "table", "view", "matview", "foreign", "sequence", "enum":
	default:
		return errors.New("этот объект переименовать нельзя: создайте новый")
	}
	if x.pg() {
		x.add("ALTER ", pgWord[x.d.Type], " ", x.table(), " RENAME TO ", x.q(x.d.To.Name))
		return nil
	}
	x.add("RENAME TABLE ", x.table(), " TO ", Ref{DB: x.d.DB, Name: x.d.To.Name}.sql(MySQL))
	return nil
}

func (x *planner) move() error {
	to := x.d.To
	if x.pg() {
		if to.Schema == "" || to.Schema == x.d.Schema {
			return errors.New("выберите другую схему")
		}
		w := pgWord[x.d.Type]
		if w == "" || x.d.Type == "schema" || x.d.Type == "trigger" {
			return errors.New("этот объект перенести нельзя")
		}
		what := x.table()
		if x.d.Type == "function" || x.d.Type == "procedure" {
			var err error
			if what, err = x.routine(); err != nil {
				return err
			}
		}
		x.add("ALTER ", w, " ", what, " SET SCHEMA ", x.q(to.Schema))
		return nil
	}
	if to.DB == "" || to.DB == x.d.DB {
		return errors.New("выберите другую базу")
	}
	x.warn("Права пользователей на таблицу не переносятся: выдайте их заново в новой базе.")
	x.add("RENAME TABLE ", x.table(), " TO ", Ref{DB: to.DB, Name: x.d.Name}.sql(MySQL))
	return nil
}

func (x *planner) copy() error {
	to := x.d.To
	if err := checkNew("новая таблица", to.Name); err != nil {
		return err
	}
	if x.t.Type != "table" {
		return errors.New("копировать можно только таблицу")
	}
	to.DB = strOr(to.DB, x.d.DB)
	var cols []string
	for _, c := range x.t.Columns {
		if c.Generated == "" {
			cols = append(cols, c.Name)
		}
	}
	if x.pg() {
		to.DB = x.d.DB
		to.Schema = strOr(to.Schema, x.d.Schema)
	}
	dst := to.sql(x.engine)
	if len(x.t.FKs) > 0 || len(x.t.Triggers) > 0 {
		x.warn("Внешние ключи и триггеры не копируются.")
	}
	if !x.pg() {
		x.add("CREATE TABLE ", dst, " LIKE ", x.table())
		if x.d.Data {
			x.add("INSERT INTO ", dst, " (", names(MySQL, cols), ") SELECT ", names(MySQL, cols), " FROM ", x.table())
		}
		return nil
	}
	x.add("CREATE TABLE ", dst, " (LIKE ", x.table(), " INCLUDING ALL)")
	var fix []string
	for _, c := range x.t.Columns {
		if !c.Auto {
			continue
		}
		if c.Extra == "" { // serial: иначе копия брала бы номера из счётчика исходной таблицы
			seq := Ref{Schema: to.Schema, Name: clipBytes(to.Name+"_"+c.Name, 58) + "_seq"}.sql(Postgres)
			x.add("CREATE SEQUENCE ", seq, " OWNED BY ", dst, ".", x.q(c.Name))
			x.add("ALTER TABLE ", dst, " ALTER COLUMN ", x.q(c.Name), " SET DEFAULT nextval(", x.lit(seq), ")")
		}
		fix = append(fix, fmt.Sprintf("SELECT setval(pg_get_serial_sequence(%s, %s), COALESCE(MAX(%s), 0) + 1, false) FROM %s", x.lit(dst), x.lit(c.Name), x.q(c.Name), dst))
	}
	if x.d.Data {
		x.add("INSERT INTO ", dst, " (", names(Postgres, cols), ") OVERRIDING SYSTEM VALUE SELECT ", names(Postgres, cols), " FROM ", x.table())
		x.p.SQL = append(x.p.SQL, fix...)
	}
	return nil
}

func (x *planner) options() error {
	if x.pg() {
		if v, ok := x.d.Set["comment"]; ok && v != x.t.Comment {
			w := "NULL"
			if v != "" {
				w = x.lit(v)
			}
			x.add("COMMENT ON ", pgWord[x.t.Type], " ", x.table(), " IS ", w)
		}
		if v := x.d.Set["owner"]; v != "" {
			x.add("ALTER ", pgWord[x.t.Type], " ", x.table(), " OWNER TO ", x.q(v))
		}
		return nil
	}
	if strings.EqualFold(x.d.Set["engine"], x.t.Engine) {
		delete(x.d.Set, "engine")
	}
	if v, ok := x.d.Set["comment"]; ok && v == x.t.Comment {
		delete(x.d.Set, "comment")
	}
	conv := x.d.Set["collation"]
	delete(x.d.Set, "collation")
	if conv == x.t.Collation {
		conv = ""
	}
	s, err := x.tableOptions()
	if err != nil {
		return err
	}
	if conv != "" {
		if !wordRe.MatchString(conv) {
			return errors.New("непонятное сопоставление")
		}
		cs, _, _ := strings.Cut(conv, "_")
		if conv == "binary" {
			cs = "binary"
		}
		s += " CONVERT TO CHARACTER SET " + cs + " COLLATE " + conv
		x.warn("Весь текст в таблице будет перекодирован. Знаки, которых нет в новой кодировке, помешают команде или заменятся на «?».")
	}
	if s == "" {
		return nil
	}
	if e := x.d.Set["engine"]; e != "" {
		x.warn("При смене движка таблица перестраивается целиком.")
		if !strings.EqualFold(e, "InnoDB") {
			x.warn("Движок %s не поддерживает транзакции и внешние ключи.", e)
		}
	}
	x.add("ALTER TABLE ", x.table(), strings.ReplaceAll(s, " CONVERT", map[bool]string{true: ", CONVERT", false: " CONVERT"}[!strings.HasPrefix(s, " CONVERT")]))
	return nil
}

func (x *planner) truncate() error {
	if x.t.Type != "table" {
		return errors.New("очистить можно только таблицу")
	}
	s := "TRUNCATE TABLE " + x.table()
	if x.pg() {
		s += " RESTART IDENTITY"
		if x.d.Cascade {
			s += " CASCADE"
			x.warn("Вместе с ней очистятся все таблицы, которые на неё ссылаются.")
		}
	}
	x.warn("Все строки таблицы %s будут удалены. Нумерация начнётся заново.", x.d.Name)
	if len(x.t.Refs) > 0 && !x.d.Cascade {
		x.warn("На таблицу ссылаются другие (%s): сервер откажет.", refNames(x.t.Refs))
	}
	x.add(s)
	return nil
}

func refNames(l []ForeignKey) string {
	var out []string
	for _, f := range l {
		if !slices.Contains(out, f.Ref.Name) {
			out = append(out, f.Ref.Name)
		}
	}
	return strings.Join(out, ", ")
}

func (x *planner) drop() error {
	w := pgWord[x.d.Type]
	if w == "" {
		return errors.New("неизвестный вид объекта")
	}
	cas := ""
	if x.pg() && x.d.Cascade {
		cas = " CASCADE"
		x.warn("Вместе с ним удалится всё, что от него зависит.")
	}
	switch x.d.Type {
	case "schema":
		if !x.pg() {
			return errors.New("в MySQL схем нет")
		}
		x.warn("Схема %s будет удалена.", x.d.Schema)
		x.add("DROP SCHEMA ", x.q(x.d.Schema), cas)
	case "trigger":
		if x.pg() {
			x.add("DROP TRIGGER ", x.q(x.d.Item), " ON ", x.table(), cas)
		} else {
			x.add("DROP TRIGGER ", Ref{DB: x.d.DB, Name: x.d.Item}.sql(MySQL))
		}
	case "function", "procedure":
		if x.pg() {
			sig, err := x.routine()
			if err != nil {
				return err
			}
			x.add("DROP ", w, " ", sig, cas)
			return nil
		}
		x.add("DROP ", w, " ", x.table())
	default:
		if x.d.Type == "table" {
			t, err := x.m.Table(x.ctx, x.engine, x.d.Ref)
			if err != nil {
				return err
			}
			x.p.Size = t.Data + t.Index
			x.warn("Таблица %s и все её строки будут удалены.", x.d.Name)
			if len(t.Refs) > 0 && cas == "" {
				x.warn("На таблицу ссылаются другие (%s): сервер откажет.", refNames(t.Refs))
			}
		}
		if !x.pg() && !slices.Contains([]string{"table", "view", "event", "sequence"}, x.d.Type) {
			return errors.New("в MySQL такого объекта нет")
		}
		x.add("DROP ", w, " ", x.table(), cas)
	}
	return nil
}

// routine — имя функции PostgreSQL с типами параметров.
func (x *planner) routine() (string, error) {
	rows, err := x.m.strs(x.ctx, Postgres, x.d.DB, "SELECT quote_ident(n.nspname) || '.' || quote_ident(p.proname) || '(' || pg_get_function_identity_arguments(p.oid) || ')' FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE p.oid = $1::oid", x.d.ID)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", errors.New("объект не найден")
	}
	return rows[0][0], nil
}

var maints = map[string]map[string]string{
	MySQL:    {"optimize": "OPTIMIZE TABLE ", "analyze": "ANALYZE TABLE ", "check": "CHECK TABLE ", "repair": "REPAIR TABLE "},
	Postgres: {"analyze": "ANALYZE ", "vacuum": "VACUUM (ANALYZE) ", "full": "VACUUM (FULL, ANALYZE) ", "reindex": "REINDEX TABLE "},
}

func (x *planner) maint() error {
	s := maints[x.engine][x.d.Item]
	if s == "" {
		return fmt.Errorf("неизвестное действие %q", x.d.Item)
	}
	if x.d.Item == "optimize" || x.d.Item == "full" || x.d.Item == "reindex" {
		x.warn("Таблица перестраивается: на это время она может быть недоступна, и нужно свободное место размером с неё.")
	}
	x.p.notx = true
	x.add(s, x.table())
	return nil
}

func (x *planner) refresh() error {
	s := "REFRESH MATERIALIZED VIEW "
	if x.d.Online {
		s += "CONCURRENTLY "
	}
	x.p.notx = true
	x.add(s, x.table())
	return nil
}

func (x *planner) toggle() error {
	on := map[bool]string{true: "ENABLE", false: "DISABLE"}[x.d.Set["on"] == "1"]
	switch {
	case x.pg() && x.d.Type == "trigger":
		x.add("ALTER TABLE ", x.table(), " ", on, " TRIGGER ", x.q(x.d.Item))
	case !x.pg() && x.d.Type == "event":
		x.add("ALTER EVENT ", x.table(), " ", on)
	default:
		return errors.New("этот объект нельзя отключить")
	}
	return nil
}

// ---------- код: представления, триггеры, процедуры, события ----------

func (x *planner) code() error {
	l := Split(x.engine, x.d.SQL)
	if len(l) != 1 {
		return fmt.Errorf("здесь должна быть одна команда CREATE, а найдено: %d", len(l))
	}
	st := l[0]
	x.p.Raw, x.p.line = true, st.Line
	w := map[string]string{"view": "VIEW", "matview": "VIEW", "trigger": "TRIGGER", "procedure": "PROCEDURE", "function": "FUNCTION", "event": "EVENT"}[x.d.Type]
	found := false
	for i := 1; i < len(st.toks) && i < 14; i++ {
		found = found || st.word(i) == w || x.d.Type == "function" && st.word(i) == "AGGREGATE"
	}
	if w == "" || st.Head() != "CREATE" || !found {
		return fmt.Errorf("ожидается команда CREATE %s", w)
	}
	item := x.d.Item != "" || x.d.Name != "" && x.d.Type != "trigger"
	if x.pg() {
		if item && x.d.Type == "trigger" {
			x.add("DROP TRIGGER ", x.q(x.d.Item), " ON ", x.table())
		}
		if item && x.d.Type == "matview" {
			x.add("DROP MATERIALIZED VIEW ", x.table())
		}
		x.add(st.Text)
		return nil
	}
	x.p.mode = "@@GLOBAL.sql_mode"
	if item && x.d.Type != "view" {
		r := x.d.Ref
		if x.d.Type == "trigger" {
			r.Name = x.d.Item
		}
		rows, err := x.m.strs(x.ctx, MySQL, "", "SHOW CREATE "+w+" "+r.sql(MySQL))
		if err != nil {
			return err
		}
		if len(rows) == 0 || len(rows[0]) < 4 {
			return errors.New("объект не найден")
		}
		x.p.mode, x.p.old = x.lit(rows[0][1]), rows[0][2]
		if x.d.Type == "event" {
			x.p.old = rows[0][3]
		}
		if x.p.old == "" {
			return errors.New("сервер не показывает прежнее определение, а без него замена опасна")
		}
		x.add("DROP ", w, " ", r.sql(MySQL))
		x.warn("Если новое определение не создастся, панель вернёт прежнее.")
	}
	x.add(st.Text)
	return nil
}

// ---------- PostgreSQL: схемы, последовательности, перечисления, расширения ----------

func (x *planner) onlyPG() error {
	if !x.pg() {
		return errors.New("это есть только в PostgreSQL")
	}
	return nil
}

func (x *planner) schemaCreate() error {
	if err := x.onlyPG(); err != nil {
		return err
	}
	if err := checkNew("схема", x.d.To.Schema); err != nil {
		return err
	}
	x.add("CREATE SCHEMA ", x.q(x.d.To.Schema))
	return nil
}

func (x *planner) schemaRename() error {
	if err := x.onlyPG(); err != nil {
		return err
	}
	if err := checkNew("схема", x.d.To.Schema); err != nil {
		return err
	}
	x.warn("Программы, которые обращаются к таблицам этой схемы, перестанут работать.")
	x.add("ALTER SCHEMA ", x.q(x.d.Schema), " RENAME TO ", x.q(x.d.To.Schema))
	return nil
}

func (x *planner) sequence() error {
	if err := x.onlyPG(); err != nil {
		return err
	}
	if err := checkNew("последовательность", x.d.Name); err != nil {
		return err
	}
	num := func(k string) (string, error) {
		v := strings.TrimSpace(x.d.Set[k])
		if v == "" {
			return "", nil
		}
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return "", errors.New("нужно целое число")
		}
		return v, nil
	}
	start, err := num("start")
	if err != nil {
		return err
	}
	step, err := num("step")
	if err != nil {
		return err
	}
	next, err := num("next")
	if err != nil {
		return err
	}
	if x.d.Item == "new" {
		s := "CREATE SEQUENCE " + x.table()
		if step != "" {
			s += " INCREMENT BY " + step
		}
		if start != "" {
			s += " START WITH " + start
		}
		x.add(s)
		return nil
	}
	s := ""
	if step != "" {
		s += " INCREMENT BY " + step
	}
	if next != "" {
		s += " RESTART WITH " + next
	}
	if s != "" {
		x.add("ALTER SEQUENCE ", x.table(), s)
	}
	return nil
}

func (x *planner) enum() error {
	if err := x.onlyPG(); err != nil {
		return err
	}
	if err := checkNew("тип", x.d.Name); err != nil {
		return err
	}
	switch x.d.Item {
	case "new":
		if len(x.d.Values) == 0 {
			return errors.New("добавьте хотя бы одно значение")
		}
		l := make([]string, len(x.d.Values))
		for i, v := range x.d.Values {
			l[i] = x.lit(v)
		}
		x.add("CREATE TYPE ", x.table(), " AS ENUM (", strings.Join(l, ", "), ")")
	case "add":
		for _, v := range x.d.Values {
			s := "ALTER TYPE " + x.table() + " ADD VALUE " + x.lit(v)
			if b := x.d.Set["before"]; b != "" {
				s += " BEFORE " + x.lit(b)
			}
			x.add(s)
		}
		x.warn("Убрать значение из перечисления потом нельзя.")
	case "rename":
		x.add("ALTER TYPE ", x.table(), " RENAME VALUE ", x.lit(x.d.Set["from"]), " TO ", x.lit(x.d.Set["to"]))
	default:
		return errors.New("неизвестное действие с типом")
	}
	return nil
}

func (x *planner) extension() error {
	if err := x.onlyPG(); err != nil {
		return err
	}
	switch x.d.Set["action"] {
	case "create":
		x.add("CREATE EXTENSION ", x.q(x.d.Item), " CASCADE")
	case "update":
		x.add("ALTER EXTENSION ", x.q(x.d.Item), " UPDATE")
	case "drop":
		x.warn("Функции и типы расширения исчезнут.")
		s := "DROP EXTENSION " + x.q(x.d.Item)
		if x.d.Cascade {
			s += " CASCADE"
		}
		x.add(s)
	default:
		return errors.New("неизвестное действие с расширением")
	}
	return nil
}

func (x *planner) dbOptions() error {
	if x.pg() {
		if v := x.d.Set["owner"]; v != "" {
			x.add("ALTER DATABASE ", x.q(x.d.DB), " OWNER TO ", x.q(v))
		}
		if v, ok := x.d.Set["comment"]; ok {
			w := "NULL"
			if v != "" {
				w = x.lit(v)
			}
			x.add("COMMENT ON DATABASE ", x.q(x.d.DB), " IS ", w)
		}
		return nil
	}
	v := x.d.Set["collation"]
	if !wordRe.MatchString(v) {
		return errors.New("выберите сопоставление")
	}
	cs, _, _ := strings.Cut(v, "_")
	x.warn("Меняется только значение по умолчанию для новых таблиц. Существующие остаются как есть.")
	x.add("ALTER DATABASE ", x.q(x.d.DB), " CHARACTER SET ", cs, " COLLATE ", v)
	return nil
}

// ---------- выполнение ----------

// RunPlan выполняет построенный план. В out пишется ход и ответы сервера.
func (m *Manager) RunPlan(ctx context.Context, engine string, d DDL, p *Plan, out io.Writer) error {
	if engine == Postgres {
		return m.applyPG(ctx, d.DB, p, out)
	}
	return m.applyMySQL(ctx, d, p, out)
}

func (m *Manager) applyPG(ctx context.Context, db string, p *Plan, out io.Writer) error {
	pool, err := m.pgPool(db)
	if err != nil {
		return err
	}
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return ctxErr(ctx, err)
	}
	defer pc.Release()
	c := pc.Conn().PgConn()
	run := func(q string) error {
		_, err := c.Exec(ctx, q).ReadAll()
		return ctxErr(ctx, err)
	}
	if err := run("SET lock_timeout = '30s'"); err != nil { // очередь за блокировкой останавливает и чтение таблицы
		return err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.Exec(rctx, "ROLLBACK; RESET lock_timeout").ReadAll()
	}()
	if !p.notx {
		if err := run("BEGIN"); err != nil {
			return err
		}
	}
	for i, q := range p.SQL {
		fmt.Fprintln(out, q+";")
		if err := run(q); err != nil {
			if p.notx && i > 0 {
				return &PartialError{i, q, err}
			}
			return err
		}
	}
	if !p.notx {
		return run("COMMIT")
	}
	return nil
}

func (m *Manager) applyMySQL(ctx context.Context, d DDL, p *Plan, out io.Writer) error {
	pool, kill, err := m.mysqlPool()
	if err != nil {
		return err
	}
	c, err := pool.Conn(ctx)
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
	mode := "'" + writeMode + "'"
	if p.mode != "" {
		mode = p.mode
	}
	for _, q := range []string{"USE " + Quote(MySQL, d.DB), "SET SESSION lock_wait_timeout=30, sql_mode=" + mode} {
		if _, err := c.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	defer func() {
		_, _ = c.ExecContext(context.WithoutCancel(ctx), "SET SESSION lock_wait_timeout=DEFAULT, sql_mode=''")
	}()
	for i, q := range p.SQL {
		fmt.Fprintln(out, q+";")
		if err := m.runDDL(ctx, c, q, p.big && !d.Rebuild, out); err != nil {
			err = ctxErr(ctx, err)
			if p.old != "" && i > 0 {
				if _, e := c.ExecContext(context.WithoutCancel(ctx), p.old); e != nil {
					return fmt.Errorf("%w. Прежнее определение вернуть не удалось: %s", err, ErrText(e))
				}
				return err
			}
			if i > 0 {
				return &PartialError{i, q, err}
			}
			return err
		}
	}
	return nil
}

func (m *Manager) runDDL(ctx context.Context, c *sql.Conn, q string, careful bool, out io.Writer) error {
	try := []string{""}
	if careful && strings.HasPrefix(q, "ALTER TABLE") {
		try = []string{",\n  ALGORITHM=INSTANT", ",\n  ALGORITHM=INPLACE, LOCK=NONE"}
	}
	for _, tail := range try {
		rows, err := c.QueryContext(ctx, q+tail)
		if err != nil {
			var my *mysql.MySQLError
			if tail != "" && errors.As(err, &my) && (my.Number == 1845 || my.Number == 1846 || my.Number == 1221 || my.Number == 1064) {
				continue
			}
			return err
		}
		// OPTIMIZE, CHECK и подобные отвечают таблицей
		cols, _ := rows.Columns()
		for rows.Next() {
			v, ptr := make([]*string, len(cols)), make([]any, len(cols))
			for i := range v {
				ptr[i] = &v[i]
			}
			if rows.Scan(ptr...) == nil && len(v) >= 4 && v[2] != nil && v[3] != nil {
				fmt.Fprintf(out, "%s: %s\n", *v[2], *v[3])
			}
		}
		err = rows.Err()
		rows.Close()
		return err
	}
	return ErrRebuild
}
