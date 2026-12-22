package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stat(ticks string) string {
	// pid (comm) state ppid ... utime stime ... prio nice threads 0 start vsize rss
	return "42 (my (we) ird) S 1 1 1 0 -1 0 0 0 0 0 " + ticks + " 0 0 0 20 0 3 0 500 1048576 10 0 0\n"
}

func TestFakeProcfs(t *testing.T) {
	root := t.TempDir()
	put(t, root, "stat", "cpu 100 0 0 900 0 0 0 0 50 0\ncpu0 50 0 0 450 0 0 0 0\ncpu1 50 0 0 450 0 0 0 0\n")
	put(t, root, "meminfo", "MemTotal: 1000 kB\nMemAvailable: 400 kB\nBuffers: 10 kB\nCached: 200 kB\nShmem: 50 kB\nSReclaimable: 10 kB\n")
	put(t, root, "uptime", "100.0 0\n")
	put(t, root, "42/stat", stat("10"))
	put(t, root, "42/cmdline", "mysql\x00-uroot\x00-pSECRET\x00--password=hunter2\x00")
	put(t, root, "42/cgroup", "0::/system.slice/nginx.service\n")
	p := &ProcMonitor{Root: root}
	l, err := p.List(false)
	if err != nil || len(l.Procs) != 1 {
		t.Fatalf("%v %+v", err, l)
	}
	pr := l.Procs[0]
	if pr.Name != "my (we) ird" || pr.PPID != 1 || pr.Threads != 3 || pr.Start != 500 || pr.Unit != "nginx" || pr.PR != 20 {
		t.Fatalf("разбор: %+v", pr)
	}
	if strings.Contains(pr.Cmd, "SECRET") || strings.Contains(pr.Cmd, "hunter2") {
		t.Fatalf("пароль виден: %q", pr.Cmd)
	}
	if l.Sys.MemUsed != 600*1024 || l.Sys.MemCache != 160*1024 || l.CPUs != 2 {
		t.Fatalf("память/ядра: %+v", l.Sys)
	}
	time.Sleep(750 * time.Millisecond)
	// процесс отработал 100 тиков из 200 прошедших на двух ядрах → 100 % одного ядра
	put(t, root, "stat", "cpu 200 0 0 1000 0 0 0 0 999 0\ncpu0 150 0 0 450 0 0 0 0\ncpu1 50 0 0 550 0 0 0 0\n")
	put(t, root, "42/stat", stat("110"))
	l, _ = p.List(false)
	if got := l.Procs[0].CPU; got < 99 || got > 101 {
		t.Fatalf("CPU процесса %v (guest не должен учитываться)", got)
	}
	if c := l.Sys.Cores; c[0] < 99 || c[1] > 1 {
		t.Fatalf("ядра: %v", c)
	}
}

func TestMaskSecrets(t *testing.T) {
	for in, leak := range map[string]string{
		"app --token abc123":                "abc123",
		"app --api-key=zzz":                 "zzz",
		"curl https://bob:pa55@host/x":      "pa55",
		"env DB_PASSWORD=qwerty run":        "qwerty",
		"mysqldump -u root -pTopSecret db":  "TopSecret",
		"php x.php secret=s3 other=visible": "s3",
	} {
		if out := MaskSecrets(in); strings.Contains(out, leak) {
			t.Errorf("%q → %q", in, out)
		}
	}
	for _, same := range []string{"nginx: master process /usr/sbin/nginx -g daemon on;", "sshd -p 2222", "mkdir -p /var/www"} {
		if out := MaskSecrets(same); out != same {
			t.Errorf("лишнее скрытие: %q → %q", same, out)
		}
	}
	if MaskEnv("AWS_SECRET_ACCESS_KEY=abc") != "AWS_SECRET_ACCESS_KEY=***" || MaskEnv("PATH=/bin") != "PATH=/bin" {
		t.Error("окружение")
	}
}

func TestHexAddr(t *testing.T) {
	if ip, port := hexAddr("0100007F:1F90"); ip != "127.0.0.1" || port != 8080 {
		t.Fatal(ip, port)
	}
}

func TestDetailsSelf(t *testing.T) {
	p := &ProcMonitor{}
	l, err := p.List(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GSP_TEST_TOKEN", "x")
	for _, pr := range l.Procs {
		if pr.PID != os.Getpid() {
			continue
		}
		d, err := p.Details(Target{PID: pr.PID, Start: pr.Start}, false)
		if err != nil || d.FDCount == 0 || len(d.Threads) == 0 || d.Exe == "" {
			t.Fatalf("карточка: %v %+v", err, d)
		}
		if _, err := p.Details(Target{PID: pr.PID, Start: pr.Start + 1}, false); err == nil {
			t.Fatal("чужой момент запуска должен отклоняться")
		}
		return
	}
	t.Fatal("себя не нашли")
}

func FuzzParseStat(f *testing.F) {
	f.Add(stat("1"))
	f.Add("1 () S")
	f.Fuzz(func(t *testing.T, s string) { parseStat(s); unitOf(s); hexAddr(s) })
}
