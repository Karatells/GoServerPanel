package system

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestDiffer(t *testing.T) {
	var d Differ
	a := ProcList{Procs: []Proc{{PID: 1, Start: 1, CPU: 1}, {PID: 2, Start: 2}, {PID: 3, Start: 3}}}
	if f := d.Next(a); f.Type != "full" || len(f.Procs) != 3 {
		t.Fatalf("%+v", f)
	}
	b := ProcList{Procs: []Proc{{PID: 1, Start: 1, CPU: 5, Age: 9}, {PID: 3, Start: 30}, {PID: 4, Start: 4}}}
	f := d.Next(b)
	if f.Type != "delta" || f.Seq != 2 || len(f.Upd) != 1 || f.Upd[0]["cpu"] != 5.0 || len(f.Upd[0]) != 2 || len(f.Add) != 2 || len(f.Del) != 2 {
		t.Fatalf("%+v", f)
	}
	if f := d.Next(b); len(f.Upd)+len(f.Add)+len(f.Del) != 0 {
		t.Fatalf("без изменений кадр пустой: %+v", f)
	}
}

func TestSched(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	// сразу после запуска cmdline ещё может быть пустой
	for i := 0; i < 100; i++ {
		if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", c.Process.Pid)); len(b) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _, start, err := readStat(c.Process.Pid)
	if err != nil {
		t.Skip(err)
	}
	tg := Target{PID: c.Process.Pid, Start: start}
	all := Affinity(tg.PID)
	if len(all) == 0 {
		t.Skip("affinity недоступна")
	}
	if err := SetAffinity(tg, all[:1]); err != nil {
		t.Fatal(err)
	}
	if got := Affinity(tg.PID); len(got) != 1 || got[0] != all[0] {
		t.Fatal(got)
	}
	if err := IONice(tg, 3, 0); err != nil {
		t.Fatal(err)
	}
	if class, _ := IOPriority(tg.PID); class != 3 {
		t.Fatal(class)
	}
	if err := IONice(Target{PID: os.Getpid()}, 2, 4); err == nil {
		t.Fatal("себя трогать нельзя")
	}
}
