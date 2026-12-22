package system

import (
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SysInfo — общие показатели для шапки экрана процессов.
type SysInfo struct {
	CPU       float64    `json:"cpu"`
	Cores     []float64  `json:"cores"`
	Load      [3]float64 `json:"load"`
	Uptime    int64      `json:"uptime"`
	MemTotal  uint64     `json:"mem_total"`
	MemUsed   uint64     `json:"mem_used"`
	MemCache  uint64     `json:"mem_cache"`
	MemBuf    uint64     `json:"mem_buffers"`
	SwapTotal uint64     `json:"swap_total"`
	SwapUsed  uint64     `json:"swap_used"`
	NetRx     float64    `json:"net_rx"` // байт/с
	NetTx     float64    `json:"net_tx"`
	DiskRead  float64    `json:"disk_read"`
	DiskWrite float64    `json:"disk_write"`
	Temp      float64    `json:"temp,omitempty"`
	Freq      []int      `json:"freq,omitempty"` // МГц по ядрам
	// PSI: доля времени за 10 с, когда задачи ждали ресурс (cpu, memory, io)
	Pressure map[string]float64 `json:"pressure,omitempty"`
	uptime   float64
}

type statLine struct {
	name string
	f    []string // поля после имени: f[0] — состояние
}

// parseStat разбирает /proc/<pid>/stat: имя может содержать пробелы и скобки.
func parseStat(s string) (statLine, bool) {
	lp, rp := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if lp < 0 || rp < lp || rp+2 > len(s) {
		return statLine{}, false
	}
	f := strings.Fields(s[rp+2:])
	if len(f) < 22 {
		return statLine{}, false
	}
	return statLine{name: s[lp+1 : rp], f: f}, true
}

// cpuTotals: сумма тиков всех ядер, число ядер и пары (всего, простой) по ядрам.
func (p *ProcMonitor) cpuTotals() (total uint64, cpus int, cores [][2]uint64) {
	b, err := os.ReadFile(p.root() + "/stat")
	if err != nil {
		return 0, 1, nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		// guest и guest_nice уже входят в user и nice — берём только первые 8 полей
		vals := f[1:]
		if len(vals) > 8 {
			vals = vals[:8]
		}
		var sum, idle uint64
		for i, v := range vals {
			n, _ := strconv.ParseUint(v, 10, 64)
			sum += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		if f[0] == "cpu" {
			total = sum
		} else {
			cores = append(cores, [2]uint64{sum, idle})
		}
	}
	cpus = len(cores)
	if cpus == 0 {
		cpus = 1
	}
	return
}

// field возвращает число после ключа в файле вида "ключ: значение".
func field(b []byte, key string) uint64 {
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, key) {
			f := strings.Fields(l[len(key):])
			if len(f) > 0 {
				n, _ := strconv.ParseUint(f[0], 10, 64)
				return n
			}
		}
	}
	return 0
}

var wholeDisk = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)

func rate(now, old uint64, sec float64) float64 {
	if old == 0 || now < old || sec <= 0 {
		return 0
	}
	return float64(now-old) / sec
}

func (p *ProcMonitor) sysInfo(cores [][2]uint64, since time.Duration) SysInfo {
	root, sec := p.root(), since.Seconds()
	var s SysInfo
	var busy float64
	for i, c := range cores {
		v := 0.0
		if i < len(p.prevCores) && c[0] > p.prevCores[i][0] {
			dt, di := float64(c[0]-p.prevCores[i][0]), float64(c[1])-float64(p.prevCores[i][1])
			v = (1 - di/dt) * 100
		}
		if v < 0 {
			v = 0
		}
		busy += v
		s.Cores = append(s.Cores, v)
	}
	if len(cores) > 0 {
		s.CPU = busy / float64(len(cores))
	}
	p.prevCores = cores
	for _, res := range []string{"cpu", "memory", "io"} {
		b, err := os.ReadFile(root + "/pressure/" + res)
		if err != nil {
			continue
		}
		if _, after, ok := strings.Cut(string(b), "some avg10="); ok {
			v, _, _ := strings.Cut(after, " ")
			if n, err := strconv.ParseFloat(v, 64); err == nil {
				if s.Pressure == nil {
					s.Pressure = map[string]float64{}
				}
				s.Pressure[res] = n
			}
		}
	}
	if p.Root == "" {
		for i := range cores {
			b, err := os.ReadFile("/sys/devices/system/cpu/cpu" + strconv.Itoa(i) + "/cpufreq/scaling_cur_freq")
			if err != nil {
				break
			}
			khz, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			s.Freq = append(s.Freq, khz/1000)
		}
	}
	if b, err := os.ReadFile(root + "/loadavg"); err == nil {
		f := strings.Fields(string(b))
		for i := 0; i < 3 && i < len(f); i++ {
			s.Load[i], _ = strconv.ParseFloat(f[i], 64)
		}
	}
	if b, err := os.ReadFile(root + "/uptime"); err == nil {
		s.uptime, _ = strconv.ParseFloat(strings.Fields(string(b) + " 0")[0], 64)
		s.Uptime = int64(s.uptime)
	}
	if b, err := os.ReadFile(root + "/meminfo"); err == nil {
		kb := func(k string) uint64 { return field(b, k+":") * 1024 }
		s.MemTotal, s.MemBuf, s.SwapTotal = kb("MemTotal"), kb("Buffers"), kb("SwapTotal")
		if a := kb("MemAvailable"); a <= s.MemTotal {
			s.MemUsed = s.MemTotal - a
		}
		if c := kb("Cached") + kb("SReclaimable"); c > kb("Shmem") {
			s.MemCache = c - kb("Shmem")
		}
		if f := kb("SwapFree"); f <= s.SwapTotal {
			s.SwapUsed = s.SwapTotal - f
		}
	}
	if b, err := os.ReadFile(root + "/net/dev"); err == nil {
		var now [2]uint64
		for _, l := range strings.Split(string(b), "\n") {
			name, rest, ok := strings.Cut(l, ":")
			f := strings.Fields(rest)
			if !ok || strings.TrimSpace(name) == "lo" || len(f) < 9 {
				continue
			}
			rx, _ := strconv.ParseUint(f[0], 10, 64)
			tx, _ := strconv.ParseUint(f[8], 10, 64)
			now[0] += rx
			now[1] += tx
		}
		s.NetRx, s.NetTx = rate(now[0], p.prevNet[0], sec), rate(now[1], p.prevNet[1], sec)
		p.prevNet = now
	}
	if b, err := os.ReadFile(root + "/diskstats"); err == nil {
		var now [2]uint64
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) < 10 || !wholeDisk.MatchString(f[2]) {
				continue
			}
			r, _ := strconv.ParseUint(f[5], 10, 64)
			w, _ := strconv.ParseUint(f[9], 10, 64)
			now[0] += r * 512
			now[1] += w * 512
		}
		s.DiskRead, s.DiskWrite = rate(now[0], p.prevDisk[0], sec), rate(now[1], p.prevDisk[1], sec)
		p.prevDisk = now
	}
	if b, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp"); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			s.Temp = v / 1000
		}
	}
	return s
}

// unitOf находит службу systemd в пути cgroup.
func unitOf(cgroup string) string {
	for _, l := range strings.Split(cgroup, "\n") {
		parts := strings.Split(l, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			if strings.HasSuffix(parts[i], ".service") {
				return strings.TrimSuffix(parts[i], ".service")
			}
		}
	}
	return ""
}

// listenInodes: inode слушающего сокета → порт.
func listenInodes(root string) map[string]int {
	out := map[string]int{}
	for _, s := range sockets(root) {
		if s.State == "LISTEN" || (strings.HasPrefix(s.Proto, "udp") && s.RemotePort == 0) {
			out[s.inode] = s.LocalPort
		}
	}
	return out
}

func portsOf(dir string, listen map[string]int) []int {
	seen := map[int]bool{}
	var out []int
	ents, err := os.ReadDir(dir + "/fd")
	if err != nil {
		return nil
	}
	for _, e := range ents {
		t, err := os.Readlink(dir + "/fd/" + e.Name())
		if err != nil || !strings.HasPrefix(t, "socket:[") {
			continue
		}
		if port, ok := listen[strings.TrimSuffix(t[8:], "]")]; ok && !seen[port] {
			seen[port] = true
			out = append(out, port)
		}
	}
	sort.Ints(out)
	return out
}

func clip(s string, n int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", " "), "?")
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// ---------- скрытие секретов ----------

var (
	secretFlag = regexp.MustCompile(`(?i)(--?[a-z0-9_-]*(?:pass(?:word|wd)?|token|secret|apikey|api-key|private-key)[a-z0-9_-]*[= \x00])[^ \x00]+`)
	secretKV   = regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:pass(?:word|wd)?|token|secret|key)=)[^ \x00&]+`)
	mysqlShort = regexp.MustCompile(`((?:mysql|mariadb|mysqldump|mysqladmin)\b[^\n]*?[ \x00]-p)[^ \x00-]+`)
	urlCreds   = regexp.MustCompile(`([a-z][a-z0-9+.-]*://[^/ \x00:@]+:)[^@ \x00/]+@`)
)

// MaskSecrets прячет пароли и ключи в командной строке. Это эвристика: гарантии нет.
func MaskSecrets(s string) string {
	s = mysqlShort.ReplaceAllString(s, "${1}***")
	s = urlCreds.ReplaceAllString(s, "${1}***@")
	s = secretFlag.ReplaceAllString(s, "${1}***")
	return secretKV.ReplaceAllString(s, "${1}***")
}

var secretName = regexp.MustCompile(`(?i)(pass|token|secret|key|credential|cookie|auth|dsn)`)

// MaskEnv прячет значения переменных с «секретными» именами.
func MaskEnv(kv string) string {
	k, v, ok := strings.Cut(kv, "=")
	if ok && v != "" && secretName.MatchString(k) {
		return k + "=***"
	}
	return MaskSecrets(kv)
}
