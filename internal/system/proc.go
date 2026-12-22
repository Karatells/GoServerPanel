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
}

type ProcList struct {
	Procs   []Proc `json:"procs"`
	CPUs    int    `json:"cpus"`
	Running int    `json:"running"`
	Threads int    `json:"threads"`
}

type ProcMonitor struct {
	mu        sync.Mutex
	prev      map[int]uint64
	prevTotal uint64
	prevAt    time.Time
	last      ProcList
	users     map[uint32]string
	usersAt   time.Time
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

func cpuTotals() (total uint64, cpus int) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 1
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] == "cpu" {
			for _, v := range f[1:] {
				n, _ := strconv.ParseUint(v, 10, 64)
				total += n
			}
		} else {
			cpus++
		}
	}
	if cpus == 0 {
		cpus = 1
	}
	return
}

// List возвращает текущие процессы. CPU считается по разнице между двумя вызовами;
// слишком частые вызовы получают прошлый результат.
func (p *ProcMonitor) List() (ProcList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last.Procs != nil && time.Since(p.prevAt) < 700*time.Millisecond {
		return p.last, nil
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return ProcList{}, err
	}
	p.loadUsers()
	total, cpus := cpuTotals()
	var memTotal uint64
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "MemTotal:") {
				f := strings.Fields(l)
				if len(f) > 1 {
					n, _ := strconv.ParseUint(f[1], 10, 64)
					memTotal = n * 1024
				}
			}
		}
	}
	var uptime float64
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		uptime, _ = strconv.ParseFloat(strings.Fields(string(b) + " ")[0], 64)
	}
	dTotal := float64(0)
	if p.prevTotal != 0 && total > p.prevTotal {
		dTotal = float64(total - p.prevTotal)
	}
	page := uint64(os.Getpagesize())
	cur := map[int]uint64{}
	out := ProcList{CPUs: cpus, Procs: []Proc{}}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + e.Name()
		raw, err := os.ReadFile(dir + "/stat")
		if err != nil {
			continue // процесс уже завершился
		}
		s := string(raw)
		lp, rp := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if lp < 0 || rp < lp || rp+2 > len(s) {
			continue
		}
		f := strings.Fields(s[rp+2:])
		if len(f) < 22 {
			continue
		}
		num := func(i int) uint64 { n, _ := strconv.ParseUint(f[i], 10, 64); return n }
		ppid, _ := strconv.Atoi(f[1])
		ticks := num(11) + num(12)
		nice, _ := strconv.Atoi(f[16])
		pr := Proc{PID: pid, PPID: ppid, Name: s[lp+1 : rp], State: f[0], Nice: nice, Threads: int(num(17)),
			RSS: num(21) * page, CPUTime: float64(ticks) / clkTck, Age: uptime - float64(num(19))/clkTck}
		if pr.Age < 0 {
			pr.Age = 0
		}
		if st, err := os.Stat(dir); err == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok {
				pr.User = p.users[sys.Uid]
				if pr.User == "" {
					pr.User = strconv.Itoa(int(sys.Uid))
				}
			}
		}
		if cl, err := os.ReadFile(dir + "/cmdline"); err == nil && len(cl) > 0 {
			pr.Cmd = strings.TrimSpace(strings.ReplaceAll(strings.TrimRight(string(cl), "\x00"), "\x00", " "))
		}
		if pr.Cmd == "" {
			pr.Kernel, pr.Cmd = true, "["+pr.Name+"]"
		}
		if memTotal > 0 {
			pr.Mem = float64(pr.RSS) / float64(memTotal) * 100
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
	p.prev, p.prevTotal, p.prevAt, p.last = cur, total, time.Now(), out
	return out, nil
}

var signals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL, "HUP": syscall.SIGHUP, "INT": syscall.SIGINT,
	"STOP": syscall.SIGSTOP, "CONT": syscall.SIGCONT, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2,
}

func processCheck(pid int) error {
	if pid <= 1 {
		return fmt.Errorf("системный процесс трогать нельзя")
	}
	if pid == os.Getpid() {
		return fmt.Errorf("это сама панель: используйте перезапуск службы или обновление")
	}
	cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return fmt.Errorf("процесс %d не найден", pid)
	}
	if len(cl) == 0 {
		return fmt.Errorf("потоки ядра трогать нельзя")
	}
	return nil
}

// Signal отправляет сигнал процессу.
func Signal(pid int, name string) error {
	sig, ok := signals[strings.ToUpper(strings.TrimPrefix(strings.ToUpper(name), "SIG"))]
	if !ok {
		return fmt.Errorf("неизвестный сигнал %q", name)
	}
	if err := processCheck(pid); err != nil {
		return err
	}
	return syscall.Kill(pid, sig)
}

// Renice меняет приоритет (nice от -20 до 19).
func Renice(pid, nice int) error {
	if nice < -20 || nice > 19 {
		return fmt.Errorf("nice должен быть от -20 до 19")
	}
	if err := processCheck(pid); err != nil {
		return err
	}
	return syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice)
}
