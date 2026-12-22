package system

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Proc — строка таблицы процессов (как в htop).
type Proc struct {
	PID     int     `json:"pid"`
	PPID    int     `json:"ppid"`
	User    string  `json:"user"`
	Name    string  `json:"name"`
	Cmd     string  `json:"cmd"`
	State   string  `json:"state"`
	CPU     float64 `json:"cpu"` // % одного ядра, как в htop
	Mem     float64 `json:"mem"` // % от физической памяти
	RSS     uint64  `json:"rss"`
	Threads int     `json:"threads"`
	Nice    int     `json:"nice"`
	CPUTime float64 `json:"cpu_time"` // секунды
	Age     float64 `json:"age"`      // секунды с запуска
	Kernel  bool    `json:"kernel"`
	Start   uint64  `json:"start"`           // момент запуска в тиках: вместе с PID однозначно задаёт процесс
	Guard   string  `json:"guard,omitempty"` // "no" — трогать нельзя, "danger" — только с паролем
	PR      int     `json:"pr"`
	Virt    uint64  `json:"virt"`
	Shr     uint64  `json:"shr"`
	Unit    string  `json:"unit,omitempty"`  // служба systemd
	Read    float64 `json:"read"`            // байт/с с диска
	Write   float64 `json:"write"`           // байт/с на диск
	Ports   []int   `json:"ports,omitempty"` // слушаемые порты
}

type ProcList struct {
	Procs   []Proc  `json:"procs"`
	CPUs    int     `json:"cpus"`
	Running int     `json:"running"`
	Threads int     `json:"threads"`
	Sys     SysInfo `json:"sys"`
}

type ProcMonitor struct {
	mu        sync.Mutex
	prev      map[int]uint64
	prevTotal uint64
	prevAt    time.Time
	last      ProcList
	users     map[uint32]string
	usersAt   time.Time

	Root      string // корень procfs, по умолчанию /proc (для тестов)
	prevIO    map[int][2]uint64
	prevCores [][2]uint64
	prevNet   [2]uint64
	prevDisk  [2]uint64
	lastPorts bool
	history   []Point
}

func (p *ProcMonitor) root() string {
	if p.Root != "" {
		return p.Root
	}
	return "/proc"
}

const clkTck = 100 // USER_HZ на всех поддерживаемых платформах Linux

func (p *ProcMonitor) loadUsers() {
	if p.users != nil && time.Since(p.usersAt) < time.Minute {
		return
	}
	p.users, p.usersAt = map[uint32]string{}, time.Now()
	b, _ := os.ReadFile("/etc/passwd")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) > 2 {
			if id, err := strconv.ParseUint(f[2], 10, 32); err == nil {
				if _, dup := p.users[uint32(id)]; !dup {
					p.users[uint32(id)] = f[0]
				}
			}
		}
	}
}

// List возвращает текущие процессы. CPU и скорости считаются по разнице между двумя
// вызовами; слишком частые вызовы получают прошлый результат. ports — собрать
// слушаемые порты (это заметно дороже остального).
func (p *ProcMonitor) List(ports bool) (ProcList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last.Procs != nil && time.Since(p.prevAt) < 700*time.Millisecond && (p.lastPorts || !ports) {
		return p.last, nil
	}
	root := p.root()
	ents, err := os.ReadDir(root)
	if err != nil {
		return ProcList{}, err
	}
	p.loadUsers()
	total, cpus, cores := p.cpuTotals()
	sys := p.sysInfo(cores, time.Since(p.prevAt))
	elapsed := time.Since(p.prevAt).Seconds()
	dTotal := float64(0)
	if p.prevTotal != 0 && total > p.prevTotal {
		dTotal = float64(total - p.prevTotal)
	}
	var listen map[string]int
	if ports {
		listen = listenInodes(root)
	}
	page := uint64(os.Getpagesize())
	cur, curIO := map[int]uint64{}, map[int][2]uint64{}
	out := ProcList{CPUs: cpus, Procs: []Proc{}, Sys: sys}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := root + "/" + e.Name()
		raw, err := os.ReadFile(dir + "/stat")
		if err != nil {
			continue // процесс уже завершился
		}
		st, ok := parseStat(string(raw))
		if !ok {
			continue
		}
		num := func(i int) uint64 { n, _ := strconv.ParseUint(st.f[i], 10, 64); return n }
		ppid, _ := strconv.Atoi(st.f[1])
		ticks := num(11) + num(12)
		pri, _ := strconv.Atoi(st.f[15])
		nice, _ := strconv.Atoi(st.f[16])
		pr := Proc{PID: pid, PPID: ppid, Name: st.name, State: st.f[0], PR: pri, Nice: nice, Threads: int(num(17)),
			Start: num(19), Virt: num(20), RSS: num(21) * page, CPUTime: float64(ticks) / clkTck,
			Age: sys.uptime - float64(num(19))/clkTck}
		if pr.Age < 0 {
			pr.Age = 0
		}
		if fi, err := os.Stat(dir); err == nil {
			if u, ok := fi.Sys().(*syscall.Stat_t); ok {
				pr.User = p.users[u.Uid]
				if pr.User == "" {
					pr.User = strconv.Itoa(int(u.Uid))
				}
			}
		}
		if cl, err := os.ReadFile(dir + "/cmdline"); err == nil && len(cl) > 0 {
			pr.Cmd = clip(MaskSecrets(strings.TrimRight(string(cl), "\x00")), 600)
		}
		if pr.Cmd == "" {
			pr.Kernel, pr.Cmd = true, "["+pr.Name+"]"
		}
		pr.Guard = guardOf(pid, ppid, pr.Name, pr.Kernel)
		if b, err := os.ReadFile(dir + "/statm"); err == nil {
			if f := strings.Fields(string(b)); len(f) > 2 {
				n, _ := strconv.ParseUint(f[2], 10, 64)
				pr.Shr = n * page
			}
		}
		if b, err := os.ReadFile(dir + "/cgroup"); err == nil {
			pr.Unit = unitOf(string(b))
		}
		if b, err := os.ReadFile(dir + "/io"); err == nil {
			io := [2]uint64{field(b, "read_bytes:"), field(b, "write_bytes:")}
			curIO[pid] = io
			if old, ok := p.prevIO[pid]; ok && elapsed > 0 && io[0] >= old[0] && io[1] >= old[1] {
				pr.Read, pr.Write = float64(io[0]-old[0])/elapsed, float64(io[1]-old[1])/elapsed
			}
		}
		if len(listen) > 0 {
			pr.Ports = portsOf(dir, listen)
		}
		if sys.MemTotal > 0 {
			pr.Mem = float64(pr.RSS) / float64(sys.MemTotal) * 100
		}
		cur[pid] = ticks
		if old, ok := p.prev[pid]; ok && dTotal > 0 && ticks >= old {
			pr.CPU = float64(ticks-old) / dTotal * float64(cpus) * 100
		}
		if pr.State == "R" {
			out.Running++
		}
		out.Threads += pr.Threads
		out.Procs = append(out.Procs, pr)
	}
	sort.Slice(out.Procs, func(i, j int) bool { return out.Procs[i].PID < out.Procs[j].PID })
	if dTotal > 0 && sys.MemTotal > 0 {
		p.history = append(p.history, Point{CPU: sys.CPU, Mem: float64(sys.MemUsed) / float64(sys.MemTotal) * 100})
		if len(p.history) > historyLen {
			p.history = p.history[len(p.history)-historyLen:]
		}
	}
	p.prev, p.prevIO, p.prevTotal, p.prevAt, p.last, p.lastPorts = cur, curIO, total, time.Now(), out, ports
	return out, nil
}

var signals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL, "HUP": syscall.SIGHUP, "INT": syscall.SIGINT,
	"QUIT": syscall.SIGQUIT, "STOP": syscall.SIGSTOP, "CONT": syscall.SIGCONT, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2,
}

// guardOf: насколько опасно трогать процесс.
func guardOf(pid, ppid int, name string, kernel bool) string {
	switch {
	case pid <= 1 || kernel || pid == os.Getpid():
		return "no"
	case name == "sshd" || strings.HasPrefix(name, "systemd") || name == "dbus-daemon":
		return "danger"
	case ppid == 1 && (name == "nginx" || name == "mariadbd" || name == "mysqld" || name == "postgres" || strings.HasPrefix(name, "php-fpm")):
		return "danger" // главный процесс службы: лучше перезапускать службу
	}
	return ""
}

// Target — процесс, выбранный на экране.
type Target struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

// pidfd_open и pidfd_send_signal: номера одинаковы на всех архитектурах.
const (
	sysPidfdSendSignal = 424
	sysPidfdOpen       = 434
)

func readStat(pid int) (name string, ppid int, start uint64, err error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, fmt.Errorf("процесс уже завершён")
	}
	s := string(raw)
	lp, rp := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if lp < 0 || rp < lp || rp+2 > len(s) {
		return "", 0, 0, fmt.Errorf("не удалось прочитать процесс")
	}
	f := strings.Fields(s[rp+2:])
	if len(f) < 20 {
		return "", 0, 0, fmt.Errorf("не удалось прочитать процесс")
	}
	ppid, _ = strconv.Atoi(f[1])
	start, _ = strconv.ParseUint(f[19], 10, 64)
	return s[lp+1 : rp], ppid, start, nil
}

// Inspect проверяет, что цель — тот же процесс, и возвращает его имя и уровень защиты.
func Inspect(t Target) (name, guard string, err error) {
	if t.PID <= 1 {
		return "", "no", fmt.Errorf("системный процесс трогать нельзя")
	}
	name, ppid, start, err := readStat(t.PID)
	if err != nil {
		return "", "", err
	}
	if start != t.Start {
		return name, "", fmt.Errorf("процесс уже завершён, номер %d занят другим", t.PID)
	}
	cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", t.PID))
	if err != nil {
		return name, "", fmt.Errorf("процесс уже завершён")
	}
	guard = guardOf(t.PID, ppid, name, len(cl) == 0)
	if guard == "no" {
		if t.PID == os.Getpid() {
			return name, guard, fmt.Errorf("это сама панель: используйте перезапуск службы")
		}
		return name, guard, fmt.Errorf("системный процесс или поток ядра трогать нельзя")
	}
	return name, guard, nil
}

// pin удерживает процесс дескриптором: после этого номер не может перейти к другому.
func pin(t Target) (int, error) {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(t.PID), 0, 0)
	if errno != 0 {
		return -1, fmt.Errorf("pidfd_open: %w", errno)
	}
	if _, _, err := Inspect(t); err != nil {
		syscall.Close(int(fd))
		return -1, err
	}
	return int(fd), nil
}

// Signal отправляет сигнал именно тому процессу, который видел пользователь.
func Signal(t Target, name string) error {
	sig, ok := signals[strings.TrimPrefix(strings.ToUpper(name), "SIG")]
	if !ok {
		return fmt.Errorf("неизвестный сигнал %q", name)
	}
	if _, _, err := Inspect(t); err != nil {
		return err
	}
	fd, err := pin(t)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if _, _, errno := syscall.Syscall6(sysPidfdSendSignal, uintptr(fd), uintptr(sig), 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// Renice меняет приоритет (nice от -20 до 19).
func Renice(t Target, nice int) error {
	if nice < -20 || nice > 19 {
		return fmt.Errorf("nice должен быть от -20 до 19")
	}
	fd, err := pin(t)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Setpriority(syscall.PRIO_PROCESS, t.PID, nice)
}
