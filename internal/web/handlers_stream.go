package web

import (
	"encoding/json"
	"net/http"
	"time"

	"goserverpanel/internal/system"
	"goserverpanel/internal/ws"
)

type streamOp struct {
	Op       string `json:"op"` // subscribe, pause, resume, full
	Interval int    `json:"interval"`
	Ports    bool   `json:"ports"`
}

// handleProcStream шлёт процессы кадрами, пока открыта страница. Сборщик общий и работает,
// только когда кто-то подписан.
func (a *App) handleProcStream(w http.ResponseWriter, r *http.Request) {
	c, err := ws.Accept(w, r)
	if err != nil {
		return
	}
	defer c.Close()
	ops := make(chan streamOp, 8)
	done := make(chan struct{})
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		defer close(done)
		for {
			op, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m streamOp
			if op == ws.OpText && json.Unmarshal(b, &m) == nil {
				select {
				case ops <- m:
				case <-quit:
					return
				}
			}
		}
	}()

	var diff system.Differ
	interval, ports, paused := 2*time.Second, false, false
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	send := func(first bool) bool {
		// выход из панели или смена роли обрывают поток
		if u, _, _, ok := a.authenticate(r); !ok || u.Role != a.userFrom(r).Role {
			return false
		}
		l, err := a.procMon.List(ports)
		if err != nil {
			return false
		}
		f := diff.Next(l)
		if first {
			f.History = a.procMon.History()
		}
		b, err := json.Marshal(f)
		return err == nil && c.WriteText(string(b)) == nil
	}
	for {
		select {
		case <-done:
			return
		case m := <-ops:
			switch m.Op {
			case "subscribe":
				interval = time.Duration(max(1000, min(m.Interval, 60000))) * time.Millisecond
				ports, paused = m.Ports, false
				diff.Reset()
				// первый замер без разницы бесполезен для CPU%
				if _, err := a.procMon.List(ports); err != nil {
					return
				}
				time.Sleep(800 * time.Millisecond)
				if !send(true) {
					return
				}
				timer.Reset(interval)
			case "pause":
				paused = true
				timer.Stop()
			case "resume":
				if paused {
					paused = false
					timer.Reset(0)
				}
			case "full":
				diff.Reset()
			}
		case <-timer.C:
			if !send(false) {
				return
			}
			timer.Reset(interval)
		}
	}
}
