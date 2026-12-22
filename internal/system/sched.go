package system

// Приоритет диска (ionice) и привязка к ядрам. Действуют на все потоки процесса.

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

type cpuMask [16]uint64 // до 1024 ядер

func ioprioCalls() (set, get uintptr, err error) {
	switch runtime.GOARCH {
	case "amd64":
		return 251, 252, nil
	case "arm64":
		return 30, 31, nil
	}
	return 0, 0, fmt.Errorf("ionice не поддерживается на %s", runtime.GOARCH)
}

func taskIDs(pid int) []int {
	ents, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	out := []int{}
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		out = []int{pid}
	}
	return out
}

// forThreads выполняет действие над каждым потоком; завершившиеся пропускаются.
func forThreads(t Target, do func(tid int) syscall.Errno) error {
	fd, err := pin(t)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	for _, tid := range taskIDs(t.PID) {
		if errno := do(tid); errno != 0 && errno != syscall.ESRCH {
			return errno
		}
	}
	return nil
}

// IONice задаёт класс (1 — реального времени, 2 — обычный, 3 — только в простое) и уровень 0–7.
func IONice(t Target, class, level int) error {
	if class < 1 || class > 3 || level < 0 || level > 7 {
		return fmt.Errorf("класс 1–3, уровень 0–7")
	}
	if class == 3 {
		level = 0
	}
	set, _, err := ioprioCalls()
	if err != nil {
		return err
	}
	return forThreads(t, func(tid int) syscall.Errno {
		_, _, errno := syscall.Syscall(set, 1, uintptr(tid), uintptr(class<<13|level))
		return errno
	})
}

// IOPriority читает текущие класс и уровень (0, 0 — не задано).
func IOPriority(pid int) (class, level int) {
	_, get, err := ioprioCalls()
	if err != nil {
		return 0, 0
	}
	v, _, errno := syscall.Syscall(get, 1, uintptr(pid), 0)
	if errno != 0 {
		return 0, 0
	}
	return int(v >> 13), int(v & 0x1fff)
}

// SetAffinity разрешает процессу работать только на перечисленных ядрах.
func SetAffinity(t Target, cpus []int) error {
	if len(cpus) == 0 {
		return fmt.Errorf("выберите хотя бы одно ядро")
	}
	var mask cpuMask
	for _, c := range cpus {
		if c < 0 || c >= len(mask)*64 {
			return fmt.Errorf("нет ядра %d", c)
		}
		mask[c/64] |= 1 << (c % 64)
	}
	return forThreads(t, func(tid int) syscall.Errno {
		_, _, errno := syscall.Syscall(syscall.SYS_SCHED_SETAFFINITY, uintptr(tid), unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask)))
		return errno
	})
}

// Affinity возвращает ядра, на которых может работать процесс.
func Affinity(pid int) []int {
	var mask cpuMask
	_, _, errno := syscall.Syscall(syscall.SYS_SCHED_GETAFFINITY, uintptr(pid), unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask)))
	out := []int{}
	if errno != 0 {
		return out
	}
	for c := 0; c < len(mask)*64; c++ {
		if mask[c/64]&(1<<(c%64)) != 0 {
			out = append(out, c)
		}
	}
	return out
}
