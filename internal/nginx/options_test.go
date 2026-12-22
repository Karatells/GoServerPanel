package nginx

import (
	"strings"
	"testing"

	"goserverpanel/internal/store"
)

func optSite() store.Site {
	return store.Site{ID: "abc123", Domain: "a.test", Aliases: []string{"www.a.test"}, Root: "/var/www/a.test", CertID: "1", Enabled: true, Cache: true}
}

func TestOptionsRender(t *testing.T) {
	s := optSite()
	s.Options = store.SiteOptions{IPv6: true, DefaultServer: true, CanonicalHost: true, Maintenance: true, MaintenanceAllow: []string{"10.0.0.1"},
		HSTS: 300, TryFiles: "spa", Autoindex: true, Page404: "/404.html", Allow: []string{"10.0.0.0/8"}, Deny: []string{"10.0.0.9"},
		RateLimit: 10, ConnLimit: 5, SecurityHeaders: true, Headers: []store.Header{{Name: "X-A", Value: "b c"}}, CORSOrigins: []string{"https://x.test"},
		AuthUsers: []store.AuthUser{{Name: "bob", Password: "password123"}}}
	if err := Validate(&s, "/var/www"); err != nil {
		t.Fatal(err)
	}
	if s.Options.AuthUsers[0].Password != "" || !strings.HasPrefix(s.Options.AuthUsers[0].Hash, "{SSHA}") {
		t.Fatal("пароль должен храниться только хешем")
	}
	got := Render(s, &TLS{Cert: "/c", Key: "/k"}, "", "/log", "")
	for _, want := range []string{"listen [::]:443 ssl http2 default_server;", "return 301 https://a.test$request_uri;", "geo $gsp_maint_abc123 {",
		"error_page 503 @gsp_maintenance;", `Strict-Transport-Security "max-age=300"`, "try_files $uri $uri/ /index.html;", "autoindex on;",
		"deny 10.0.0.9;", "allow 10.0.0.0/8;\n    deny all;", "auth_basic_user_file /etc/nginx/gsp-auth/a.test.htpasswd;",
		"limit_req zone=gsp_req_abc123 burst=20 nodelay;", "limit_conn gsp_conn_abc123 5;", `add_header X-A "b c" always;`, "map $http_origin $gsp_cors_abc123 {"} {
		if !strings.Contains(got, want) {
			t.Errorf("нет %q", want)
		}
	}
	if _, err := Parse(got); err != nil {
		t.Fatal(err)
	}
	// в каждом из двух server заголовок есть на уровне server и в location статики
	if n := strings.Count(got, `add_header X-A "b c" always;`); n != 4 {
		t.Errorf("заголовок повторён %d раз, ожидалось 4", n)
	}
}

func TestOptionsRejected(t *testing.T) {
	for name, o := range map[string]store.SiteOptions{
		"ip":      {Allow: []string{"10.0.0.1; include /x"}},
		"header":  {Headers: []store.Header{{Name: "X", Value: `a"; include /x; "`}}},
		"var":     {Headers: []store.Header{{Name: "X", Value: "$host"}}},
		"origin":  {CORSOrigins: []string{`https://a" 1; "`}},
		"page":    {Page404: "/a; return 200"},
		"index":   {Index: []string{"a;b"}},
		"user":    {AuthUsers: []store.AuthUser{{Name: "a:b", Password: "password123"}}},
		"nopass":  {AuthUsers: []store.AuthUser{{Name: "a"}}},
		"front":   {TryFiles: "front"},
		"negrate": {RateLimit: -1},
	} {
		s := optSite()
		s.Options = o
		if err := Validate(&s, "/var/www"); err == nil {
			t.Errorf("%s: должно отклоняться", name)
		}
	}
}
