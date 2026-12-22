package nginx

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"goserverpanel/internal/execx"
)

// StatusAddr — локальный адрес страницы stub_status, которую создаёт панель.
const StatusAddr = "127.0.0.1:18089"

var moduleRe = regexp.MustCompile(`--(?:with|add(?:-dynamic)?)[-_=]?([A-Za-z0-9_./-]*module[A-Za-z0-9_-]*)`)

// Capabilities — версия и модули установленной сборки.
type Capabilities struct {
	Version string   `json:"version"`
	Modules []string `json:"modules"`
}

func parseBuild(out string) (c Capabilities) {
	c.Modules = []string{}
	if _, v, ok := strings.Cut(out, "nginx version: "); ok {
		c.Version, _, _ = strings.Cut(v, "\n")
	}
	seen := map[string]bool{}
	for _, m := range moduleRe.FindAllStringSubmatch(out, -1) {
		name := filepath.Base(m[1])
		if !seen[name] {
			seen[name] = true
			c.Modules = append(c.Modules, name)
		}
	}
	return c
}

func (m *Manager) Capabilities(ctx context.Context) Capabilities {
	out, _ := m.Run.Do(ctx, execx.Opts{}, m.Cfg.NginxBin, "-V")
	return parseBuild(out)
}

// Effective — вся действующая конфигурация одним текстом (nginx -T).
func (m *Manager) Effective(ctx context.Context) (string, error) {
	return m.Run.Do(ctx, execx.Opts{}, m.Cfg.NginxBin, "-T")
}

// Status читает stub_status; пусто, если страница не включена.
func Status(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+StatusAddr+"/gsp_status", nil)
	if err != nil {
		return ""
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil || res.StatusCode != 200 || !strings.HasPrefix(string(b), "Active connections") {
		return ""
	}
	return string(b)
}

// ErrorLog — хвост общего журнала ошибок nginx.
func (m *Manager) ErrorLog(n int) string {
	out, _ := tailFile(filepath.Join(m.Cfg.NginxLogDir, "error.log"), n)
	return out
}
