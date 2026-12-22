package nginx

// Реестр директив общего уровня: из него строятся форма настроек, проверка значений и пресеты.
// Ни один шаблон не допускает ; { } # и кавычки, поэтому значение не может добавить директиву.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Directive описывает одну настройку.
type Directive struct {
	Key     string   `json:"key"`
	Block   string   `json:"block"` // "" — главный контекст, иначе events/http
	Section string   `json:"section"`
	Title   string   `json:"title"`
	Help    string   `json:"help"`
	Default string   `json:"default"` // значение самого nginx, если директивы нет
	Options []string `json:"options,omitempty"`
	re      *regexp.Regexp
}

const (
	reInt  = `\d{1,7}`
	reSize = `\d{1,6}[kKmMgG]?`
	reTime = `\d{1,6}(ms|[smhd])?`
)

func dir(block, section, key, title, def, re, help string) Directive {
	return Directive{Key: key, Block: block, Section: section, Title: title, Default: def, Help: help, re: regexp.MustCompile(`^(?:` + re + `)$`)}
}

func onoff(block, section, key, title, def, help string) Directive {
	d := dir(block, section, key, title, def, `on|off`, help)
	d.Options = []string{"on", "off"}
	return d
}

func enum(block, section, key, title, def, help string, opts ...string) Directive {
	d := dir(block, section, key, title, def, strings.Join(opts, "|"), help)
	d.Options = opts
	return d
}

// Registry — все настройки, доступные в форме.
var Registry = []Directive{
	dir("", "Процессы", "worker_processes", "Рабочие процессы", "1", `auto|\d{1,3}`, "auto — по числу ядер процессора"),
	dir("", "Процессы", "worker_rlimit_nofile", "Лимит открытых файлов", "", `\d{3,7}`, "Обычно вдвое больше числа соединений"),
	dir("", "Процессы", "worker_priority", "Приоритет процессов (nice)", "0", `-?(1?\d|20)`, "Отрицательное значение — выше приоритет"),
	dir("", "Процессы", "worker_shutdown_timeout", "Ожидание при перезагрузке", "", reTime, "Через сколько принудительно завершать старые процессы"),

	dir("events", "События", "worker_connections", "Соединений на процесс", "512", `\d{2,6}`, "Сколько клиентов один процесс обслуживает одновременно"),
	onoff("events", "События", "multi_accept", "Принимать все соединения сразу", "off", "Полезно при частых коротких запросах"),
	onoff("events", "События", "accept_mutex", "Очередь приёма соединений", "off", "Процессы принимают соединения по очереди"),

	onoff("http", "Передача файлов", "sendfile", "Отправка файлов ядром", "off", "Быстрее раздаёт статику"),
	onoff("http", "Передача файлов", "tcp_nopush", "Полные пакеты (tcp_nopush)", "off", "Работает вместе с sendfile"),
	onoff("http", "Передача файлов", "tcp_nodelay", "Без задержки мелких пакетов", "on", ""),
	dir("http", "Передача файлов", "open_file_cache", "Кэш открытых файлов", "off", `off|max=\d{1,7}( inactive=`+reTime+`)?`, "Например: max=10000 inactive=30s"),
	dir("http", "Передача файлов", "open_file_cache_valid", "Перепроверять кэш файлов", "60s", reTime, ""),

	dir("http", "Таймауты", "keepalive_timeout", "Keep-alive", "75s", reTime+`( `+reTime+`)?`, "Сколько держать соединение открытым после ответа"),
	dir("http", "Таймауты", "keepalive_requests", "Запросов на соединение", "1000", reInt, ""),
	dir("http", "Таймауты", "client_header_timeout", "Ожидание заголовков", "60s", reTime, "Защита от медленных клиентов"),
	dir("http", "Таймауты", "client_body_timeout", "Ожидание тела запроса", "60s", reTime, ""),
	dir("http", "Таймауты", "send_timeout", "Ожидание отправки ответа", "60s", reTime, ""),
	onoff("http", "Таймауты", "reset_timedout_connection", "Сбрасывать зависшие соединения", "off", "Освобождает память после таймаута"),

	dir("http", "Буферы и лимиты", "client_max_body_size", "Максимальный размер запроса", "1m", reSize, "Общий лимит загрузок; у сайта может быть свой"),
	dir("http", "Буферы и лимиты", "client_body_buffer_size", "Буфер тела запроса", "16k", reSize, ""),
	dir("http", "Буферы и лимиты", "client_header_buffer_size", "Буфер заголовков", "1k", reSize, ""),
	dir("http", "Буферы и лимиты", "large_client_header_buffers", "Большие буферы заголовков", "4 8k", `\d{1,3} `+reSize, "Количество и размер; увеличьте при ошибке 414 или 400 из-за больших cookie"),
	dir("http", "Буферы и лимиты", "server_names_hash_bucket_size", "Корзина имён серверов", "", `32|64|128|256|512`, "Увеличьте, если nginx -t просит это из-за длинных доменов"),
	dir("http", "Буферы и лимиты", "types_hash_max_size", "Таблица MIME-типов", "1024", `\d{3,5}`, ""),

	onoff("http", "Сжатие", "gzip", "Сжатие gzip", "off", "Экономит трафик, немного нагружает процессор"),
	dir("http", "Сжатие", "gzip_comp_level", "Уровень сжатия (1–9)", "1", `[1-9]`, "Чем выше, тем меньше трафика и больше нагрузка"),
	dir("http", "Сжатие", "gzip_min_length", "Не сжимать меньше, байт", "20", reInt, ""),
	dir("http", "Сжатие", "gzip_types", "Типы для сжатия", "text/html", `(\*|[\w.+-]+/[\w.+-]+)( [\w.+-]+/[\w.+-]+)*`, "Через пробел; text/html сжимается всегда"),
	onoff("http", "Сжатие", "gzip_vary", "Заголовок Vary", "off", "Чтобы прокси хранили сжатую и обычную версии отдельно"),
	dir("http", "Сжатие", "gzip_proxied", "Сжимать ответы для прокси", "off", `(off|expired|no-cache|no-store|private|no_last_modified|no_etag|auth|any)( (expired|no-cache|no-store|private|no_last_modified|no_etag|auth))*`, "Обычно any"),

	dir("http", "TLS", "ssl_protocols", "Протоколы", "TLSv1.2 TLSv1.3", `TLSv1(\.[123])?( TLSv1(\.[123])?){0,3}`, "TLSv1 и TLSv1.1 устарели"),
	dir("http", "TLS", "ssl_ciphers", "Шифры", "HIGH:!aNULL:!MD5", `[A-Za-z0-9:!+@=_.-]{3,}`, "Список в формате OpenSSL"),
	onoff("http", "TLS", "ssl_prefer_server_ciphers", "Порядок шифров сервера", "off", ""),
	dir("http", "TLS", "ssl_session_cache", "Кэш TLS-сессий", "none", `off|none|(builtin(:\d+)? )?shared:\w{1,32}:`+reSize, "Например: shared:SSL:10m"),
	dir("http", "TLS", "ssl_session_timeout", "Срок TLS-сессии", "5m", reTime, ""),
	onoff("http", "TLS", "ssl_session_tickets", "Сессионные билеты", "on", ""),

	enum("http", "Безопасность", "server_tokens", "Версия nginx в ответах", "on", "off — не показывать версию сервера", "on", "off", "build"),
	onoff("http", "Безопасность", "server_name_in_redirect", "Имя сервера в редиректах", "off", ""),

	onoff("http", "Журналы", "log_not_found", "Писать «файл не найден» в error_log", "on", ""),
	onoff("http", "Журналы", "log_subrequest", "Писать подзапросы в access_log", "off", ""),
}

// Preset — набор значений, которым можно заполнить форму (сам ничего не применяет).
type Preset struct {
	Title  string            `json:"title"`
	Help   string            `json:"help"`
	Values map[string]string `json:"values"`
}

var Presets = []Preset{
	{"Осторожный", "Жёсткие таймауты и современный TLS, умеренные лимиты.", map[string]string{
		"server_tokens": "off", "ssl_protocols": "TLSv1.2 TLSv1.3", "ssl_session_tickets": "off",
		"client_header_timeout": "15s", "client_body_timeout": "15s", "send_timeout": "15s", "keepalive_timeout": "30s",
		"reset_timedout_connection": "on", "client_max_body_size": "8m", "worker_processes": "auto", "worker_connections": "1024",
	}},
	{"Обычный", "Разумные значения для большинства сайтов.", map[string]string{
		"server_tokens": "off", "ssl_protocols": "TLSv1.2 TLSv1.3", "worker_processes": "auto", "worker_connections": "2048",
		"sendfile": "on", "tcp_nopush": "on", "keepalive_timeout": "65s", "client_max_body_size": "64m",
		"gzip": "on", "gzip_comp_level": "5", "gzip_vary": "on", "gzip_proxied": "any", "gzip_min_length": "1024",
		"gzip_types":        "text/plain text/css text/xml text/javascript application/javascript application/json application/xml image/svg+xml",
		"ssl_session_cache": "shared:SSL:10m", "ssl_session_timeout": "1d",
	}},
	{"Высокая нагрузка", "Больше соединений и кэш файлов. Нужна память.", map[string]string{
		"worker_processes": "auto", "worker_rlimit_nofile": "65535", "worker_connections": "16384", "multi_accept": "on",
		"sendfile": "on", "tcp_nopush": "on", "tcp_nodelay": "on", "open_file_cache": "max=20000 inactive=60s", "open_file_cache_valid": "60s",
		"keepalive_timeout": "20s", "keepalive_requests": "10000", "reset_timedout_connection": "on",
		"gzip": "on", "gzip_comp_level": "2", "gzip_min_length": "1024", "ssl_session_cache": "shared:SSL:50m", "ssl_session_timeout": "1d",
	}},
}

// External ищет настройки http, заданные в conf.d: задать их ещё и в nginx.conf нельзя
// (nginx ответит «directive is duplicate»). Возвращает директива → файл.
func (m *Manager) External() map[string]string {
	out := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(m.confDir(), "conf.d", "*.conf"))
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		f, err := Parse(string(b))
		if err != nil {
			continue
		}
		for _, n := range f.Nodes {
			if n.IsBlk {
				continue
			}
			for _, d := range Registry {
				if d.Block == "http" && d.Key == n.Name {
					out[d.Key] = "conf.d/" + filepath.Base(p)
				}
			}
		}
	}
	return out
}
