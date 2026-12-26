package dbx

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestAccounts(t *testing.T) {
	each(t, []string{"CREATE TABLE a (id INT PRIMARY KEY, s TEXT, secret TEXT)", "INSERT INTO a VALUES (1,'x','y')"}, []string{"CREATE TABLE a (id serial PRIMARY KEY, s text)", "INSERT INTO a (s) VALUES ('x')"}, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		const u, pass = "gsp_test_u'1", `пароль'"\ 1`
		do := func(o AccountOp) []string {
			t.Helper()
			if o.Name == "" {
				o.Name = u
			}
			p, err := m.PlanAccount(ctx, eng, o)
			if err != nil {
				t.Fatalf("%s: %v", o.Op, err)
			}
			if strings.Contains(strings.Join(p.SQL, "\n"), "пароль") {
				t.Fatal("пароль виден в плане")
			}
			if err := m.ApplyAccount(ctx, eng, p); err != nil {
				t.Fatalf("%s: %v\n%s", o.Op, ErrText(err), strings.Join(p.SQL, "\n"))
			}
			return p.SQL
		}
		for _, n := range []string{u, "gsp_test_u2"} {
			if p, err := m.PlanAccount(ctx, eng, AccountOp{Op: "drop", Name: n}); err == nil {
				_ = m.ApplyAccount(ctx, eng, p)
			}
		}
		info := func() *AccountInfo {
			t.Helper()
			i, err := m.Account(ctx, eng, u, "localhost", "gsp_test_dbx")
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		right := func(level string) (r Right) {
			for _, x := range info().Rights {
				if x.Level == level && (x.DB == "" || x.DB == "gsp_test_dbx") {
					r = x
				}
			}
			slices.Sort(r.Privs)
			return
		}
		db := Right{DB: "gsp_test_dbx"}
		do(AccountOp{Op: "create", Pass: pass, Attrs: map[string]bool{"LOGIN": true}, Preset: "site", Right: db})
		if _, err := m.PlanAccount(ctx, eng, AccountOp{Op: "password", Name: u, Pass: "short"}); err == nil {
			t.Error("короткий пароль")
		}

		// набора «Сайт» хватает движку сайта
		as := func(qs ...string) error {
			if eng == MySQL {
				c := mysql.NewConfig()
				c.Net, c.Addr, c.User, c.Passwd, c.DBName = "unix", m.MySQLSocket, u, pass, "gsp_test_dbx"
				k, err := mysql.NewConnector(c)
				if err != nil {
					return err
				}
				d := sql.OpenDB(k)
				defer d.Close()
				for _, q := range qs {
					if _, err := d.Exec(q); err != nil {
						return fmt.Errorf("%s: %w", q, err)
					}
				}
				return nil
			}
			return m.write(ctx, eng, "gsp_test_dbx", func(e execFn) error {
				for _, q := range append([]string{"SET LOCAL ROLE " + Quote(eng, u)}, qs...) {
					if _, err := e(q, nil); err != nil {
						return fmt.Errorf("%s: %w", q, err)
					}
				}
				return nil
			})
		}
		auto := map[string]string{MySQL: "INT AUTO_INCREMENT PRIMARY KEY", Postgres: "serial PRIMARY KEY"}[eng]
		if err := as("SELECT * FROM a", "INSERT INTO a "+map[string]string{MySQL: "VALUES (5,'x','')", Postgres: "(s) VALUES ('z')"}[eng], "CREATE TABLE wp (id "+auto+", s varchar(20))", "ALTER TABLE wp ADD c int", "CREATE INDEX wpi ON wp (c)", "INSERT INTO wp (s) VALUES ('1')", "CREATE VIEW wpv AS SELECT * FROM wp", "SELECT * FROM wpv", "DROP VIEW wpv", "DROP TABLE wp"); err != nil {
			t.Error("набор «Сайт»:", err)
		}
		if err := as("SELECT * FROM " + map[string]string{MySQL: "mysql.user", Postgres: "pg_authid"}[eng]); err == nil {
			t.Error("сайт прочитал пароли сервера")
		}
		l, err := m.Accounts(ctx, eng)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(l, func(a Account) bool { return a.Name == u })
		if i < 0 || !l[i].Login || l[i].Super || l[i].NoPass || eng == MySQL && fmt.Sprint(l[i].DBs) != "[gsp_test_dbx]" {
			t.Errorf("список: %+v", l)
		}

		do(AccountOp{Op: "lock"})
		if a := info(); a.Login {
			t.Error("не заблокирован")
		}
		do(AccountOp{Op: "unlock"})
		if eng == MySQL {
			if got := right("db"); fmt.Sprint(got.Privs) != fmt.Sprint(func() []string { x := slices.Clone(SitePrivs); slices.Sort(x); return x }()) || got.Mask != `gsp\_test\_dbx` {
				t.Error("набор", got)
			}
			do(AccountOp{Op: "grant", Right: Right{Level: "db", DB: "gsp_test_dbx", Privs: []string{"SELECT", "DELETE HISTORY"}[:1], Grant: true}})
			if got := right("db"); fmt.Sprint(got.Privs, got.Grant) != "[SELECT] true" {
				t.Error("урезан", got)
			}
			do(AccountOp{Op: "revoke", Right: Right{Level: "db", DB: "gsp_test_dbx"}})
			do(AccountOp{Op: "grant", Right: Right{Level: "column", DB: "gsp_test_dbx", Table: "a", Cols: []string{"id", "s"}, Privs: []string{"SELECT", "UPDATE"}}})
			if err := as("SELECT id, s FROM a", "UPDATE a SET s = 'q' WHERE id = 1"); err != nil {
				t.Error(err)
			}
			if err := as("SELECT secret FROM a"); err == nil {
				t.Error("закрытый столбец прочитан")
			}
			if got := right("column"); fmt.Sprint(got.Cols) != "[id s]" {
				t.Error("столбцы", got)
			}
			do(AccountOp{Op: "revoke", Right: Right{Level: "column", DB: "gsp_test_dbx", Table: "a", Cols: []string{"id", "s"}, Privs: []string{"SELECT", "UPDATE"}}})
			do(AccountOp{Op: "grant", Right: Right{Level: "table", DB: "gsp_test_dbx", Table: "a", Privs: []string{"SELECT", "INSERT"}}})
			do(AccountOp{Op: "grant", Right: Right{Level: "server", Privs: []string{"PROCESS"}}})
			if got := info(); len(got.Rights) != 2 || strings.Contains(strings.Join(got.Grants, " "), "'*") {
				t.Errorf("%+v", got)
			}
			do(AccountOp{Op: "limits", Limits: map[string]string{"conn": "5", "queries": "1000"}})
			if got := info().Limits; got["conn"] != "5" || got["queries"] != "1000" {
				t.Error("ограничения", got)
			}
			do(AccountOp{Op: "rename", To: "gsp_test_u2", ToHost: "10.0.%"})
			if a, err := m.account(ctx, eng, "gsp_test_u2", "10.0.%"); err != nil || a.Limits["conn"] != "5" {
				t.Error(a, err)
			}
			do(AccountOp{Op: "drop", Name: "gsp_test_u2", Host: "10.0.%"})
			for _, o := range []AccountOp{{Op: "drop", Name: "root"}, {Op: "password", Name: "mariadb.sys", Pass: "12345678"}, {Op: "password", Name: "mysql.sys", Pass: "12345678"}, {Op: "create", Name: "x", Host: "a' b", Pass: "12345678"}} {
				if _, err := m.PlanAccount(ctx, eng, o); err == nil {
					t.Error("разрешено", o)
				}
			}
			return
		}
		// таблица, созданная позже владельцем базы, доступна
		if err := m.write(ctx, eng, "gsp_test_dbx", func(e execFn) error { _, err := e("CREATE TABLE later (id int)", nil); return err }); err != nil {
			t.Fatal(err)
		}
		if err := as("INSERT INTO later VALUES (1)"); err != nil {
			t.Error("будущая таблица:", err)
		}
		do(AccountOp{Op: "grant", Right: Right{Level: "table", DB: "gsp_test_dbx", Schema: "public", Table: "a", Privs: []string{"SELECT"}}})
		if err := as("SELECT * FROM a"); err != nil {
			t.Error(err)
		}
		if err := as("DELETE FROM a"); err == nil {
			t.Error("удалил без права")
		}
		do(AccountOp{Op: "revoke", Right: Right{Level: "future", DB: "gsp_test_dbx", Schema: "public"}})
		do(AccountOp{Op: "revoke", Right: Right{Level: "table", DB: "gsp_test_dbx", Schema: "public"}})
		if err := as("SELECT * FROM later"); err == nil {
			t.Error("права остались")
		}
		do(AccountOp{Op: "preset", Preset: "read", Right: db})
		if err := as("SELECT * FROM later"); err != nil {
			t.Error(err)
		}
		do(AccountOp{Op: "attrs", Attrs: map[string]bool{"CREATEDB": true}, Limits: map[string]string{"conn": "3"}, Until: "2030-01-01"})
		if a := info(); fmt.Sprint(a.Attrs, a.Limits["conn"]) != "[CREATEDB INHERIT]3" || !strings.HasPrefix(a.Until, "2030") {
			t.Errorf("%+v", a.Account)
		}
		do(AccountOp{Op: "create", Name: "gsp_test_u2"})
		do(AccountOp{Op: "member", To: "gsp_test_u2"})
		if a := info(); fmt.Sprint(a.In) != "[gsp_test_u2]" {
			t.Error(a.In)
		}
		if _, err := m.PlanAccount(ctx, eng, AccountOp{Op: "member", Name: u, To: m.PGUser}); err == nil {
			t.Error("членство в postgres")
		}
		if err := as("CREATE TABLE mine (id int)"); err != nil {
			t.Error(err)
		}
		do(AccountOp{Op: "owner", Right: db})
		do(AccountOp{Op: "rename", To: "gsp_test_u3"})
		do(AccountOp{Op: "drop", Name: "gsp_test_u3"})
		do(AccountOp{Op: "drop", Name: "gsp_test_u2"})
		if r, err := m.strs(ctx, eng, "gsp_test_dbx", "SELECT tableowner FROM pg_tables WHERE tablename = 'mine'"); err != nil || fmt.Sprint(r) != "[["+m.PGUser+"]]" {
			t.Error("таблица потеряна", r, err)
		}
	})
}
