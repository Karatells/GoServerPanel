package dbx

import (
	"context"
	"strings"
	"testing"
)

func TestSchemaSearch(t *testing.T) {
	my := []string{
		"CREATE TABLE p (a INT, b INT, n VARCHAR(50) COMMENT 'имя', PRIMARY KEY (a, b)) COMMENT 'родитель'",
		"CREATE TABLE c (id BIGINT AUTO_INCREMENT PRIMARY KEY, pa INT, pb INT, txt LONGTEXT, d DATE, m DECIMAL(10,2) NOT NULL DEFAULT 1.5, bin BLOB, e ENUM('Новый','старый'), CONSTRAINT f FOREIGN KEY (pa, pb) REFERENCES p (a, b))",
		"CREATE VIEW v AS SELECT id FROM c",
		"INSERT INTO p VALUES (1,2,'Скидка 50% _x_'),(3,4,'\\\\ ''кавычка''')",
		"INSERT INTO c (pa, pb, txt, d, m, bin, e) VALUES (1,2,CONCAT(REPEAT('я',6000),'ИГОЛКА в стоге'),'2024-05-06',42.10,x'8950','Новый'),(3,4,NULL,'2023-01-01',7,NULL,'старый')",
	}
	pg := []string{
		"CREATE TABLE p (a int, b int, n text, PRIMARY KEY (a, b))", "COMMENT ON TABLE p IS 'родитель'", "COMMENT ON COLUMN p.n IS 'имя'", "CREATE TYPE e AS ENUM ('Новый','старый')",
		"CREATE TABLE c (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, pa int, pb int, txt text, d date, m numeric(10,2) NOT NULL DEFAULT 1.5, bin bytea, e e, CONSTRAINT f FOREIGN KEY (pa, pb) REFERENCES p (a, b))",
		"CREATE VIEW v AS SELECT id FROM c",
		"INSERT INTO p VALUES (1,2,'Скидка 50% _x_'),(3,4,'\\ ''кавычка''')",
		"INSERT INTO c (pa, pb, txt, d, m, bin, e) VALUES (1,2,repeat('я',6000)||'ИГОЛКА в стоге','2024-05-06',42.10,'\\x8950','Новый'),(3,4,NULL,'2023-01-01',7,NULL,'старый')",
	}
	each(t, my, pg, func(t *testing.T, m *Manager, eng string, ref func(string) Ref) {
		ctx := context.Background()
		l, err := m.Schema(ctx, eng, "gsp_test_dbx")
		if err != nil || len(l) != 3 {
			t.Fatal(l, err)
		}
		by := map[string]*SchemaTable{}
		for _, x := range l {
			by[x.Name] = x
		}
		p, c := by["p"], by["c"]
		if len(p.Cols) != 3 || !p.Cols[1].Key || p.Cols[2].Key || p.Cols[2].Comment != "имя" || p.Comment != "родитель" || by["v"].Type != "view" {
			t.Errorf("%+v", p)
		}
		if len(c.FKs) != 1 || strings.Join(c.FKs[0].Cols, ",") != "pa,pb" || strings.Join(c.FKs[0].RefCols, ",") != "a,b" || c.FKs[0].Ref.Name != "p" || c.Cols[0].Default == "" || !strings.HasPrefix(c.Cols[5].Default, "1.5") {
			t.Errorf("%+v", c)
		}
		find := func(s Search) (out []string) {
			t.Helper()
			s.DB = "gsp_test_dbx"
			err := m.Search(ctx, eng, s, func(h Hit) error {
				if h.T == "skip" {
					t.Error(h.Name, h.Error)
				}
				for _, r := range h.Rows {
					for _, x := range r {
						if len([]rune(x.Text)) > hitWide {
							t.Error("длинно")
						}
						out = append(out, h.Name+"."+x.Col+"="+x.Text)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		for _, x := range []struct {
			s    Search
			n    int
			want string
		}{
			{Search{Text: "иголка"}, 1, "ИГОЛКА в стоге"}, {Search{Text: "50% _"}, 1, "p.n="}, {Search{Text: "50%_"}, 0, ""}, {Search{Text: `\ 'к`}, 1, "p.n="},
			{Search{Text: "2024-05"}, 1, "c.d=2024-05-06"}, {Search{Text: "42.1"}, 1, "c.m=42.10"}, {Search{Text: "старый", Exact: true}, 1, "c.e="}, {Search{Text: "стар", Exact: true}, 0, ""},
			{Search{Text: "3", Exact: true}, 2, ""}, {Search{Text: "3", Exact: true, Tables: []Ref{ref("p")}}, 1, "p.a=3"},
		} {
			got := find(x.s)
			if len(got) != x.n || x.n > 0 && !strings.Contains(strings.Join(got, "\n"), x.want) {
				t.Errorf("%+v: %q", x.s, got)
			}
		}
		if m.Search(ctx, eng, Search{DB: "gsp_test_dbx", Text: " "}, nil) == nil {
			t.Error("пустой поиск")
		}
	})
}
