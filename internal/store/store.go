// Package store — встроенное хранилище состояния панели (атомарно сохраняемый JSON, 0600).
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type User struct {
	ID          string    `json:"id"`
	Username    string    `json:"username"`
	PassHash    string    `json:"-"`
	Role        string    `json:"role"` // admin | viewer
	TOTPSecret  string    `json:"-"`
	TOTPEnabled bool      `json:"totp_enabled"`
	Created     time.Time `json:"created"`
}

type ProxyRule struct {
	Path      string   `json:"path"`
	Upstreams []string `json:"upstreams"`
	WebSocket bool     `json:"websocket"`
	Balance   string   `json:"balance"` // round_robin | least_conn | ip_hash

	Keepalive      int      `json:"keepalive,omitempty"`
	ConnectTimeout int      `json:"connect_timeout,omitempty"` // секунды; 0 — по умолчанию nginx
	ReadTimeout    int      `json:"read_timeout,omitempty"`
	SendTimeout    int      `json:"send_timeout,omitempty"`
	NoBuffering    bool     `json:"no_buffering,omitempty"`
	StripPrefix    bool     `json:"strip_prefix,omitempty"` // убирать Path из адреса запроса к upstream
	VerifyTLS      bool     `json:"verify_tls,omitempty"`
	Headers        []Header `json:"headers,omitempty"`
	CacheZone      string   `json:"cache_zone,omitempty"`
	CacheValid     string   `json:"cache_valid,omitempty"`
	Retry          bool     `json:"retry,omitempty"` // при 502–504 пробовать следующий сервер
}

// Location — свой маршрут сайта.
type Location struct {
	Match     string `json:"match"` // "", =, ^~, ~, ~*
	Path      string `json:"path"`
	Action    string `json:"action"` // files, redirect, status, deny, custom
	Alias     string `json:"alias,omitempty"`
	TryFiles  string `json:"try_files,omitempty"` // "" или spa
	Autoindex bool   `json:"autoindex,omitempty"`
	Expires   string `json:"expires,omitempty"`
	Target    string `json:"target,omitempty"`
	Code      int    `json:"code,omitempty"`
	Extra     string `json:"extra,omitempty"`
}

type Redirect struct {
	From string `json:"from"`
	To   string `json:"to"`
	Code int    `json:"code"`
}

type Site struct {
	ID         string      `json:"id"`
	Domain     string      `json:"domain"`
	Aliases    []string    `json:"aliases"`
	Root       string      `json:"root"`
	PHPVersion string      `json:"php_version"`
	Enabled    bool        `json:"enabled"`
	ForceHTTPS bool        `json:"force_https"`
	CertID     string      `json:"cert_id"`
	Proxies    []ProxyRule `json:"proxies"`
	Redirects  []Redirect  `json:"redirects"`
	Cache      bool        `json:"cache"`
	MaxBody    string      `json:"max_body"`
	Extra      string      `json:"extra,omitempty"` // свои директивы nginx внутри server-блока
	RawConfig  string      `json:"raw_config"`      // если не пусто — используется вместо сгенерированного
	CMS        string      `json:"cms,omitempty"`
	Protected  bool        `json:"protected"` // доступ только после входа (общие аккаунты SiteUsers)
	Created    time.Time   `json:"created"`
	Options    SiteOptions `json:"options"`
	Version    int         `json:"version"` // растёт при каждом изменении: защита от одновременной правки
}

// SiteOptions — расширенные настройки домена; пустое значение ничего не добавляет в конфиг.
type SiteOptions struct {
	IPv6             bool       `json:"ipv6,omitempty"`
	DefaultServer    bool       `json:"default_server,omitempty"`
	CanonicalHost    bool       `json:"canonical_host,omitempty"` // алиасы перенаправлять на основной домен
	Maintenance      bool       `json:"maintenance,omitempty"`
	MaintenanceAllow []string   `json:"maintenance_allow,omitempty"`
	HSTS             int        `json:"hsts,omitempty"` // max-age в секундах
	HSTSSubdomains   bool       `json:"hsts_subdomains,omitempty"`
	TryFiles         string     `json:"try_files,omitempty"` // "", static, spa, front
	Index            []string   `json:"index,omitempty"`
	Autoindex        bool       `json:"autoindex,omitempty"`
	Page404          string     `json:"page_404,omitempty"`
	Page50x          string     `json:"page_50x,omitempty"`
	Allow            []string   `json:"allow,omitempty"`
	Deny             []string   `json:"deny,omitempty"`
	AuthUsers        []AuthUser `json:"auth_users,omitempty"`
	RateLimit        int        `json:"rate_limit,omitempty"` // запросов в секунду с одного IP
	RateBurst        int        `json:"rate_burst,omitempty"`
	ConnLimit        int        `json:"conn_limit,omitempty"`
	SecurityHeaders  bool       `json:"security_headers,omitempty"`
	Headers          []Header   `json:"headers,omitempty"`
	CORSOrigins      []string   `json:"cors_origins,omitempty"`
	Pool             PHPPool    `json:"php_pool"`
	AccessLog        string     `json:"access_log,omitempty"` // "" — combined, off, json
	LogBuffer        bool       `json:"log_buffer,omitempty"`
	Cache            SiteCache  `json:"fcgi_cache"`
	// защита
	TLS13Only      bool         `json:"tls13_only,omitempty"`
	HTTP3          bool         `json:"http3,omitempty"`
	ClientCA       string       `json:"client_ca,omitempty"` // пускать только с сертификатом этого CA
	ClientOptional bool         `json:"client_optional,omitempty"`
	NoSymlinks     bool         `json:"no_symlinks,omitempty"`
	Methods        []string     `json:"methods,omitempty"`
	HotlinkProtect bool         `json:"hotlink_protect,omitempty"`
	HotlinkAllow   []string     `json:"hotlink_allow,omitempty"`
	CSP            string       `json:"csp,omitempty"`
	CSPReportOnly  bool         `json:"csp_report_only,omitempty"`
	StaticRules    []StaticRule `json:"static_rules,omitempty"`
	FcgiTimeout    int          `json:"fcgi_timeout,omitempty"`
	FcgiBigBuffers bool         `json:"fcgi_big_buffers,omitempty"`
	Locations      []Location   `json:"locations,omitempty"`
}

// PHPPool — отдельный пул PHP-FPM сайта; по умолчанию выключен (общий пул версии).
type PHPPool struct {
	Enabled       bool   `json:"enabled,omitempty"`
	MaxChildren   int    `json:"max_children,omitempty"`
	MemoryLimit   string `json:"memory_limit,omitempty"`
	MaxExecution  int    `json:"max_execution,omitempty"`
	UploadMax     string `json:"upload_max,omitempty"`
	DisplayErrors bool   `json:"display_errors,omitempty"`
}

// AuthUser — пользователь входа по паролю; Password приходит из формы и не хранится.
type AuthUser struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type CertMeta struct {
	Serial    string    `json:"serial"`
	CAID      string    `json:"ca_id"`          // пусто — устаревший единственный CA ("default")
	Kind      string    `json:"kind,omitempty"` // client — сертификат посетителя
	Domain    string    `json:"domain"`
	SANs      []string  `json:"sans"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	Revoked   bool      `json:"revoked"`
	RevokedAt time.Time `json:"revoked_at,omitempty"`
}

type Audit struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	IP     string    `json:"ip"`
	Action string    `json:"action"`
	Detail string    `json:"detail"`
}

// SiteUser — общий аккаунт для входа на защищённые сайты (не имеет доступа к панели).
type SiteUser struct {
	ID       string    `json:"id"`
	Username string    `json:"username"`
	PassHash string    `json:"pass_hash"`
	Created  time.Time `json:"created"`
}

// DBQuery — закладка SQL-редактора.
type DBQuery struct {
	ID     string    `json:"id"`
	Engine string    `json:"engine"`
	Name   string    `json:"name"`
	DB     string    `json:"db"`
	SQL    string    `json:"sql"`
	User   string    `json:"user"`
	Time   time.Time `json:"time"`
}

// DBPrefs — данные раздела «Базы».
type DBPrefs struct {
	Queries  []DBQuery  `json:"queries,omitempty"`
	Schedule []DBBackup `json:"schedule,omitempty"`
	Servers  []DBServer `json:"servers,omitempty"`
}

// DBServer — удалённый сервер баз.
type DBServer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Engine  string `json:"engine"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	Secret  string `json:"secret,omitempty"` // пароль, зашифрованный ключом из db.key
	DB      string `json:"db,omitempty"`
	TLS     string `json:"tls,omitempty"`
	CA      string `json:"ca,omitempty"`
	SSHHost string `json:"ssh_host,omitempty"`
	SSHPort int    `json:"ssh_port,omitempty"`
	SSHUser string `json:"ssh_user,omitempty"`
}

// DBBackup — копии базы по расписанию.
type DBBackup struct {
	Engine string `json:"engine"`
	DB     string `json:"db"`
	Every  string `json:"every"` // day, week
	Day    int    `json:"day"`   // день недели, 0 — воскресенье
	Hour   int    `json:"hour"`
	Keep   int    `json:"keep"`
	// Files — копии, сделанные по расписанию: только их удаляет ограничение Keep.
	Files []string  `json:"files,omitempty"`
	Since time.Time `json:"since"` // включено
	Last  time.Time `json:"last"`  // последняя попытка
	Error string    `json:"error,omitempty"`
}

// Due — наступило ли время очередной копии.
func (s DBBackup) Due(now time.Time) bool {
	at := time.Date(now.Year(), now.Month(), now.Day(), s.Hour, 0, 0, 0, now.Location())
	if s.Every == "week" {
		at = at.AddDate(0, 0, -((int(now.Weekday()) - s.Day + 7) % 7))
	}
	if at.After(now) {
		at = at.AddDate(0, 0, map[bool]int{true: -7, false: -1}[s.Every == "week"])
	}
	return s.Last.Before(at) && s.Since.Before(at)
}

type Data struct {
	Nginx     NginxGlobal `json:"nginx_global"`
	Files     FilesPrefs  `json:"files"`
	JWTSecret string      `json:"jwt_secret"`
	Users     []User      `json:"users"`
	SiteUsers []SiteUser  `json:"site_users"`
	Sites     []Site      `json:"sites"`
	Certs     []CertMeta  `json:"certs"`
	Audit     []Audit     `json:"audit"`
	DB        DBPrefs     `json:"db"`
	// Revoked — отозванные токены (jti → exp): выход действует и после перезапуска.
	Revoked map[string]int64 `json:"revoked,omitempty"`
}

// userDisk хранит поля, скрытые в JSON API.
type userDisk struct {
	User
	PassHash   string `json:"pass_hash"`
	TOTPSecret string `json:"totp_secret"`
}

type diskData struct {
	Nginx     NginxGlobal `json:"nginx_global"`
	Files     FilesPrefs  `json:"files"`
	JWTSecret string      `json:"jwt_secret"`
	Users     []userDisk  `json:"users"`
	SiteUsers []SiteUser  `json:"site_users"`
	Sites     []Site      `json:"sites"`
	Certs     []CertMeta  `json:"certs"`
	Audit     []Audit     `json:"audit"`
	DB        DBPrefs     `json:"db"`

	Revoked map[string]int64 `json:"revoked,omitempty"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	d    Data
	seen os.FileInfo // файл, соответствующий данным в памяти
}

func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: path}
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.reload(); err != nil {
		return nil, err
	}
	if s.d.JWTSecret == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		s.d.JWTSecret = hex.EncodeToString(b)
		if err := s.save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// lockFile блокирует хранилище между процессами (служба и `-reset-password`).
func (s *Store) lockFile() (func(), error) {
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// changed сообщает, что файл на диске изменён не этим экземпляром.
func (s *Store) changed() bool {
	st, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	return s.seen == nil || !os.SameFile(st, s.seen) || !st.ModTime().Equal(s.seen.ModTime()) || st.Size() != s.seen.Size()
}

// reload читает файл в память; отсутствующий файл — не ошибка.
func (s *Store) reload() error {
	st, err := os.Stat(s.path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	var dd diskData
	if err := json.Unmarshal(raw, &dd); err != nil {
		return err
	}
	s.d, s.seen = fromDisk(dd), st
	return nil
}

// View даёт read-only доступ; функция не должна сохранять ссылки на данные.
func (s *Store) View(fn func(d *Data)) {
	s.mu.RLock()
	if s.changed() {
		s.mu.RUnlock()
		s.mu.Lock()
		if s.changed() {
			_ = s.reload() // повреждённый файл: продолжаем с данными из памяти
		}
		s.mu.Unlock()
		s.mu.RLock()
	}
	defer s.mu.RUnlock()
	fn(&s.d)
}

// Update выполняет изменение; при ошибке из fn состояние откатывается и не сохраняется.
func (s *Store) Update(fn func(d *Data) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	if s.changed() {
		if err := s.reload(); err != nil {
			return err
		}
	}
	snapshot, _ := json.Marshal(toDisk(s.d))
	if err := fn(&s.d); err != nil {
		var dd diskData
		_ = json.Unmarshal(snapshot, &dd)
		s.d = fromDisk(dd)
		return err
	}
	if len(s.d.Audit) > 2000 {
		s.d.Audit = s.d.Audit[len(s.d.Audit)-1000:]
	}
	return s.save()
}

// Clip обрезает пользовательскую строку перед записью в журнал.
func Clip(v string, n int) string {
	r := []rune(v)
	if len(r) <= n {
		return v
	}
	return string(r[:n]) + "…"
}

func toDisk(d Data) diskData {
	dd := diskData{Nginx: d.Nginx, Files: d.Files, JWTSecret: d.JWTSecret, SiteUsers: d.SiteUsers, Sites: d.Sites, Certs: d.Certs, Audit: d.Audit, DB: d.DB, Revoked: d.Revoked}
	for _, u := range d.Users {
		dd.Users = append(dd.Users, userDisk{User: u, PassHash: u.PassHash, TOTPSecret: u.TOTPSecret})
	}
	return dd
}

func fromDisk(dd diskData) Data {
	d := Data{Nginx: dd.Nginx, Files: dd.Files, JWTSecret: dd.JWTSecret, SiteUsers: dd.SiteUsers, Sites: dd.Sites, Certs: dd.Certs, Audit: dd.Audit, DB: dd.DB, Revoked: dd.Revoked}
	for _, u := range dd.Users {
		u.User.PassHash, u.User.TOTPSecret = u.PassHash, u.TOTPSecret
		d.Users = append(d.Users, u.User)
	}
	return d
}

func (s *Store) save() error {
	raw, err := json.MarshalIndent(toDisk(s.d), "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.seen, _ = os.Stat(s.path)
	return nil
}

// SiteCache — FastCGI-кэш ответов PHP.
type SiteCache struct {
	Zone        string   `json:"zone,omitempty"` // пусто — выключен
	Valid       string   `json:"valid,omitempty"`
	SkipCookies []string `json:"skip_cookies,omitempty"`
	SkipPaths   []string `json:"skip_paths,omitempty"`
}

// NginxGlobal — общие объекты nginx уровня http и stream, которыми управляет панель.
type NginxGlobal struct {
	Upstreams  []Upstream  `json:"upstreams"`
	Zones      []LimitZone `json:"zones"`
	Caches     []CacheZone `json:"caches"`
	Maps       []VarMap    `json:"maps"`
	LogFormats []LogFormat `json:"log_formats"`
	RealIP     RealIP      `json:"real_ip"`
	CatchAll   CatchAll    `json:"catch_all"`
	Streams    []Stream    `json:"streams"`
	Status     bool        `json:"status"` // локальная страница stub_status для обзора
}

type Upstream struct {
	Name      string   `json:"name"`
	Servers   []string `json:"servers"` // «host:port weight=2 backup»
	Balance   string   `json:"balance"`
	Keepalive int      `json:"keepalive"`
}

type LimitZone struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // req или conn
	Key  string `json:"key"`
	Size string `json:"size"`
	Rate string `json:"rate"` // только req: 10r/s
}

type CacheZone struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"` // fastcgi или proxy
	Keys     string `json:"keys"` // память под ключи
	MaxSize  string `json:"max_size"`
	Inactive string `json:"inactive"`
}

type MapEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type VarMap struct {
	Name    string     `json:"name"`   // новая переменная без $
	Source  string     `json:"source"` // переменная-источник (для geo — пусто или $remote_addr)
	Geo     bool       `json:"geo"`
	Default string     `json:"default"`
	Entries []MapEntry `json:"entries"`
}

type LogFormat struct {
	Name   string   `json:"name"`
	JSON   bool     `json:"json"`
	Fields []string `json:"fields"` // переменные без $
}

type RealIP struct {
	From      []string `json:"from"`
	Header    string   `json:"header"`
	Recursive bool     `json:"recursive"`
}

type CatchAll struct {
	Action         string `json:"action"` // "" — не управлять, 444 или 404
	DisableDefault bool   `json:"disable_default"`
}

type Stream struct {
	Name    string   `json:"name"`
	Listen  int      `json:"listen"`
	UDP     bool     `json:"udp"`
	Servers []string `json:"servers"`
	Timeout string   `json:"timeout"`
	Allow   []string `json:"allow"`
}

// StaticRule — свой срок кэша в браузере для перечисленных расширений.
type StaticRule struct {
	Ext     string `json:"ext"` // jpg|png
	Expires string `json:"expires"`
}

// FilesPrefs — настройки файлового менеджера. Нулевое значение: корзина включена, 30 дней.
type FilesPrefs struct {
	TrashOff  bool `json:"trash_off"`
	TrashDays int  `json:"trash_days"`
	// Roots — каталоги, разрешённые в дополнение к files_roots из config.yaml.
	Roots     []string `json:"roots,omitempty"`
	Favorites []string `json:"favorites,omitempty"`
}

// Days — срок хранения в корзине.
func (f FilesPrefs) Days() int {
	if f.TrashDays < 1 {
		return 30
	}
	return f.TrashDays
}
