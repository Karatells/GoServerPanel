package system

import (
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
)

type Socket struct {
	Proto      string `json:"proto"`
	LocalIP    string `json:"local_ip"`
	LocalPort  int    `json:"local_port"`
	RemoteIP   string `json:"remote_ip,omitempty"`
	RemotePort int    `json:"remote_port,omitempty"`
	State      string `json:"state"`
	inode      string
}

var tcpStates = map[string]string{"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1", "05": "FIN_WAIT2",
	"06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT", "09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING"}

// hexAddr разбирает адрес из /proc/net/*: 32-битные слова записаны в порядке байт процессора.
func hexAddr(s string) (string, int) {
	a, p, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0
	}
	b, err := hex.DecodeString(a)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return "", 0
	}
	for i := 0; i+3 < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	port, _ := strconv.ParseUint(p, 16, 16)
	return net.IP(b).String(), int(port)
}

func sockets(root string) []Socket {
	var out []Socket
	for _, proto := range []string{"tcp", "tcp6", "udp", "udp6"} {
		b, err := os.ReadFile(root + "/net/" + proto)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(l)
			if len(f) < 10 {
				continue
			}
			s := Socket{Proto: proto, inode: f[9]}
			s.LocalIP, s.LocalPort = hexAddr(f[1])
			s.RemoteIP, s.RemotePort = hexAddr(f[2])
			if strings.HasPrefix(proto, "tcp") {
				s.State = tcpStates[f[3]]
			}
			out = append(out, s)
		}
	}
	return out
}

type Parent struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

type Thread struct {
	TID   int     `json:"tid"`
	Name  string  `json:"name"`
	State string  `json:"state"`
	Time  float64 `json:"time"`
}

// Detail — карточка процесса.
type Detail struct {
	IOClass  int               `json:"io_class"` // 0 — не задано
	IOLevel  int               `json:"io_level"`
	Affinity []int             `json:"affinity"`
	PID      int               `json:"pid"`
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Exe      string            `json:"exe"`
	Cwd      string            `json:"cwd"`
	Unit     string            `json:"unit"`
	Parents  []Parent          `json:"parents"`
	Memory   map[string]uint64 `json:"memory"` // байты
	Files    []string          `json:"files"`
	FDCount  int               `json:"fd_count"`
	Sockets  []Socket          `json:"sockets"`
	Threads  []Thread          `json:"threads"`
	Env      []string          `json:"env"`
	Limits   []string          `json:"limits"`
	Cgroup   map[string]string `json:"cgroup"`
}

const maxList = 500

// Details собирает карточку. reveal — не скрывать секреты (только после пароля).
func (p *ProcMonitor) Details(t Target, reveal bool) (Detail, error) {
	root := p.root()
	dir := fmt.Sprintf("%s/%d", root, t.PID)
	d := Detail{PID: t.PID, Memory: map[string]uint64{}, Files: []string{}, Env: []string{}, Sockets: []Socket{}, Cgroup: map[string]string{}}
	raw, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return d, fmt.Errorf("процесс уже завершён")
	}
	st, ok := parseStat(string(raw))
	if !ok {
		return d, fmt.Errorf("не удалось прочитать процесс")
	}
	if start, _ := strconv.ParseUint(st.f[19], 10, 64); start != t.Start {
		return d, fmt.Errorf("процесс уже завершён, номер %d занят другим", t.PID)
	}
	d.Name = st.name
	d.Affinity = []int{}
	if p.Root == "" {
		d.IOClass, d.IOLevel = IOPriority(t.PID)
		d.Affinity = Affinity(t.PID)
	}
	mask, maskEnv := MaskSecrets, MaskEnv
	if reveal {
		mask = func(s string) string { return s }
		maskEnv = mask
	}
	cl, _ := os.ReadFile(dir + "/cmdline")
	d.Cmd = clip(mask(strings.TrimRight(string(cl), "\x00")), 64*1024)
	d.Exe, _ = os.Readlink(dir + "/exe")
	d.Cwd, _ = os.Readlink(dir + "/cwd")
	ppid, _ := strconv.Atoi(st.f[1])
	for i := 0; ppid > 0 && i < 32; i++ {
		b, err := os.ReadFile(fmt.Sprintf("%s/%d/stat", root, ppid))
		if err != nil {
			break
		}
		ps, ok := parseStat(string(b))
		if !ok {
			break
		}
		d.Parents = append([]Parent{{PID: ppid, Name: ps.name}}, d.Parents...)
		ppid, _ = strconv.Atoi(ps.f[1])
	}
	if b, err := os.ReadFile(dir + "/smaps_rollup"); err == nil {
		kb := func(k string) uint64 { return field(b, k+":") * 1024 }
		d.Memory["rss"], d.Memory["pss"], d.Memory["swap"] = kb("Rss"), kb("Pss"), kb("Swap")
		d.Memory["uss"] = kb("Private_Clean") + kb("Private_Dirty")
		d.Memory["anon"] = kb("Anonymous")
	}
	listen := map[string]Socket{}
	for _, s := range sockets(root) {
		listen[s.inode] = s
	}
	ents, _ := os.ReadDir(dir + "/fd")
	d.FDCount = len(ents)
	for _, e := range ents {
		target, err := os.Readlink(dir + "/fd/" + e.Name())
		if err != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") {
			if s, ok := listen[strings.TrimSuffix(target[8:], "]")]; ok && len(d.Sockets) < maxList {
				d.Sockets = append(d.Sockets, s)
			}
			continue
		}
		if len(d.Files) < maxList {
			d.Files = append(d.Files, e.Name()+" → "+target)
		}
	}
	sort.Slice(d.Sockets, func(i, j int) bool {
		a, b := d.Sockets[i], d.Sockets[j]
		if (a.State == "LISTEN") != (b.State == "LISTEN") {
			return a.State == "LISTEN"
		}
		return a.LocalPort < b.LocalPort
	})
	tasks, _ := os.ReadDir(dir + "/task")
	for _, e := range tasks {
		if len(d.Threads) >= maxList {
			break
		}
		b, err := os.ReadFile(dir + "/task/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		if ts, ok := parseStat(string(b)); ok {
			u, _ := strconv.ParseUint(ts.f[11], 10, 64)
			s, _ := strconv.ParseUint(ts.f[12], 10, 64)
			tid, _ := strconv.Atoi(e.Name())
			d.Threads = append(d.Threads, Thread{TID: tid, Name: ts.name, State: ts.f[0], Time: float64(u+s) / clkTck})
		}
	}
	env, _ := os.ReadFile(dir + "/environ")
	for _, kv := range strings.Split(string(env), "\x00") {
		if kv != "" && len(d.Env) < maxList {
			d.Env = append(d.Env, clip(maskEnv(kv), 4096))
		}
	}
	sort.Strings(d.Env)
	if b, err := os.ReadFile(dir + "/limits"); err == nil {
		d.Limits = strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	}
	if b, err := os.ReadFile(dir + "/cgroup"); err == nil {
		d.Unit = unitOf(string(b))
		if _, path, ok := strings.Cut(strings.TrimSpace(string(b)), "0::"); ok {
			for _, k := range []string{"memory.current", "memory.max", "cpu.max", "pids.current", "pids.max"} {
				if v, err := os.ReadFile("/sys/fs/cgroup" + path + "/" + k); err == nil {
					d.Cgroup[k] = strings.TrimSpace(string(v))
				}
			}
		}
	}
	return d, nil
}
