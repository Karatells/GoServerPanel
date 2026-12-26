// Package jobs — фоновые задачи с потоковым выводом (apt, установка CMS, бэкапы).
package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"goserverpanel/internal/store"
)

const maxBuf = 512 * 1024

// Progress — ход задачи: байты и объекты.
type Progress struct {
	Done       int64  `json:"done"`
	Total      int64  `json:"total"`
	Files      int    `json:"files"`
	TotalFiles int    `json:"total_files"`
	Current    string `json:"current,omitempty"`
}

type Job struct {
	ID       string
	Name     string
	kind     string // не пусто — задачу можно отменить и она видна в списке своего вида
	stop     context.CancelFunc
	progress *Progress
	mu       sync.Mutex
	status   string // running | done | failed | cancelled
	err      string
	buf      []byte
	partial  int // байты незаконченного UTF-8 символа в конце buf
	subs     map[chan []byte]struct{}
	started  time.Time
	finished time.Time
	done     chan struct{}
}

type View struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Progress *Progress `json:"progress,omitempty"`
	Status   string    `json:"status"`
	Error    string    `json:"error,omitempty"`
	Output   string    `json:"output"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
}

// SetProgress обновляет ход задачи.
func (j *Job) SetProgress(p Progress) {
	j.mu.Lock()
	j.progress = &p
	j.mu.Unlock()
}

func (j *Job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	// подписчикам уходят только целые символы: браузер рвёт WebSocket на невалидном UTF-8
	pending := append(append([]byte(nil), j.buf[len(j.buf)-j.partial:]...), p...)
	j.partial = incompleteTail(pending)
	cp := bytes.ToValidUTF8(pending[:len(pending)-j.partial], []byte("\uFFFD"))
	j.buf = append(j.buf, p...)
	if len(j.buf) > maxBuf {
		cut := len(j.buf) - maxBuf/2
		for cut < len(j.buf) && !utf8.RuneStart(j.buf[cut]) {
			cut++
		}
		j.buf = j.buf[cut:]
	}
	if len(cp) == 0 {
		return len(p), nil
	}
	for ch := range j.subs {
		select {
		case ch <- cp:
		default: // медленный подписчик не должен блокировать задачу
		}
	}
	return len(p), nil
}

// incompleteTail — сколько байт в конце образуют начало ещё не дописанного символа.
func incompleteTail(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		if t := b[len(b)-n:]; utf8.RuneStart(t[0]) {
			if utf8.FullRune(t) {
				return 0
			}
			return n
		}
	}
	return 0
}

// text — накопленный вывод без незаконченного символа (вызывать под j.mu).
func (j *Job) text() []byte {
	return bytes.ToValidUTF8(j.buf[:len(j.buf)-j.partial], []byte("\uFFFD"))
}

func (j *Job) View() View {
	j.mu.Lock()
	defer j.mu.Unlock()
	var p *Progress
	if j.progress != nil {
		c := *j.progress
		p = &c
	}
	return View{Progress: p, ID: j.ID, Name: j.Name, Status: j.status, Error: j.err, Output: string(j.text()), Started: j.started, Finished: j.finished}
}

// Subscribe возвращает накопленный вывод и канал новых фрагментов.
func (j *Job) Subscribe() (initial []byte, ch chan []byte, cancel func(), done <-chan struct{}) {
	j.mu.Lock()
	defer j.mu.Unlock()
	ch = make(chan []byte, 256)
	if j.subs == nil {
		j.subs = map[chan []byte]struct{}{}
	}
	j.subs[ch] = struct{}{}
	initial = append([]byte(nil), j.text()...)
	return initial, ch, func() {
		j.mu.Lock()
		delete(j.subs, ch)
		j.mu.Unlock()
	}, j.done
}

type Manager struct {
	mu   sync.Mutex
	jobs map[string]*Job
}

func New() *Manager { return &Manager{jobs: map[string]*Job{}} }

func (m *Manager) Get(id string) *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

// Start запускает fn в фоне. Контекст не связан с HTTP-запросом.
func (m *Manager) Start(name string, fn func(ctx context.Context, w io.Writer) error) *Job {
	return m.start("", name, func(ctx context.Context, j *Job) error { return fn(ctx, j) })
}

// StartKind запускает отменяемую задачу с прогрессом.
func (m *Manager) StartKind(kind, name string, fn func(ctx context.Context, j *Job) error) *Job {
	return m.start(kind, name, fn)
}

// List — задачи вида: выполняемые и завершённые не раньше since, новые первыми.
func (m *Manager) List(kind string, since time.Time) []View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []View{}
	for _, j := range m.jobs {
		if v := j.View(); j.kind == kind && (v.Status == "running" || v.Finished.After(since)) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Started.After(out[k].Started) })
	return out
}

// Cancel просит задачу остановиться; false — задача не отменяемая.
func (j *Job) Cancel() bool {
	if j.kind == "" {
		return false
	}
	j.stop()
	return true
}

func (m *Manager) start(kind, name string, fn func(ctx context.Context, j *Job) error) *Job {
	ctx, stop := context.WithCancel(context.Background())
	j := &Job{ID: store.NewID(), Name: name, kind: kind, stop: stop, status: "running", started: time.Now(), done: make(chan struct{})}
	m.mu.Lock()
	for id, o := range m.jobs { // чистка старых завершённых
		o.mu.Lock()
		old := o.status != "running" && time.Since(o.finished) > time.Hour
		o.mu.Unlock()
		if old {
			delete(m.jobs, id)
		}
	}
	m.jobs[j.ID] = j
	m.mu.Unlock()
	go func() {
		err := func() (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic: %v", r)
				}
			}()
			return fn(ctx, j)
		}()
		cancelled := err != nil && ctx.Err() != nil
		stop()
		j.mu.Lock()
		j.finished = time.Now()
		if cancelled {
			j.status, j.err = "cancelled", "отменено"
		} else if err != nil {
			j.status, j.err = "failed", err.Error()
		} else {
			j.status = "done"
		}
		j.mu.Unlock()
		if err != nil {
			fmt.Fprintf(j, "\n✗ Ошибка: %v\n", err)
		} else {
			fmt.Fprintf(j, "\n✓ Готово\n")
		}
		close(j.done)
	}()
	return j
}
