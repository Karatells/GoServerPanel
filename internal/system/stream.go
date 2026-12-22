package system

// Передача процессов по частям: полный снимок, затем только изменения.

import (
	"reflect"
	"strings"
)

// Point — точка истории общих показателей.
type Point struct {
	CPU float64 `json:"cpu"`
	Mem float64 `json:"mem"`
}

const historyLen = 120

// History возвращает накопленные точки (пока кто-то смотрел на процессы).
func (p *ProcMonitor) History() []Point {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Point{}, p.history...)
}

// Frame — сообщение клиенту.
type Frame struct {
	Type    string           `json:"t"` // full или delta
	Seq     int              `json:"seq"`
	Sys     SysInfo          `json:"sys"`
	CPUs    int              `json:"cpus"`
	Threads int              `json:"threads"`
	History []Point          `json:"history,omitempty"`
	Procs   []Proc           `json:"procs,omitempty"`
	Upd     []map[string]any `json:"upd,omitempty"`
	Add     []Proc           `json:"add,omitempty"`
	Del     []int            `json:"del,omitempty"`
}

// Differ помнит, что уже отправлено одному клиенту.
type Differ struct {
	seq  int
	sent map[int]Proc
}

// Reset заставляет следующий кадр быть полным.
func (d *Differ) Reset() { d.sent = nil }

var procType = reflect.TypeOf(Proc{})

// changedFields — изменившиеся поля по их JSON-именам. Возраст клиент считает сам.
func changedFields(a, b Proc) map[string]any {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	var out map[string]any
	for i := 0; i < procType.NumField(); i++ {
		name, _, _ := strings.Cut(procType.Field(i).Tag.Get("json"), ",")
		if name == "age" || reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			continue
		}
		if out == nil {
			out = map[string]any{"pid": b.PID}
		}
		out[name] = vb.Field(i).Interface()
	}
	return out
}

// Next строит кадр по очередному снимку.
func (d *Differ) Next(l ProcList) Frame {
	d.seq++
	f := Frame{Type: "delta", Seq: d.seq, Sys: l.Sys, CPUs: l.CPUs, Threads: l.Threads}
	cur := make(map[int]Proc, len(l.Procs))
	for _, p := range l.Procs {
		cur[p.PID] = p
	}
	if d.sent == nil {
		f.Type, f.Procs = "full", l.Procs
		d.sent = cur
		return f
	}
	for _, p := range l.Procs {
		old, ok := d.sent[p.PID]
		if !ok || old.Start != p.Start {
			f.Add = append(f.Add, p)
		} else if c := changedFields(old, p); c != nil {
			f.Upd = append(f.Upd, c)
		}
	}
	for pid, old := range d.sent {
		if p, ok := cur[pid]; !ok || p.Start != old.Start {
			f.Del = append(f.Del, pid)
		}
	}
	d.sent = cur
	return f
}
