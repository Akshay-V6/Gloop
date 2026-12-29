package watch

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/Akshay-V6/gloop/internal/proc"
)

// A Permit is one yes from the person. Nothing is ever closed without one. It
// covers exactly the processes and the method they were shown, works once, and
// runs out quickly.
type Permit struct {
	ID      string
	Key     string
	Name    string
	Method  string // "ask" is the X button, "stop" ends it at once
	Procs   int
	Mem     uint64
	Kept    bool
	Front   bool
	Note    string
	ids     []proc.ID
	expires time.Time
}

type Result struct {
	Status string // closed, open, background, restarted or failed
	Freed  uint64
	Error  string
}

var (
	ErrNotRunning = errors.New("that app isn't running any more")
	ErrPermit     = errors.New("that permission was already used or has run out, so nothing was closed")
)

const permitLife = 2 * time.Minute

// Plan works out what closing an app would do, and returns the question to ask.
func (r *Recorder) Plan(key string, force bool) (Permit, error) {
	if err := r.refresh(); err != nil {
		return Permit{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.apps[key]
	if a == nil {
		return Permit{}, ErrNotRunning
	}
	if a.protected != "" {
		return Permit{}, fmt.Errorf("%s can't be closed from here: %s", a.name, a.protected)
	}
	p := Permit{Key: key, Name: a.name, Method: "ask", Procs: len(a.procs), Front: a.front, Kept: r.keep[key], Note: notes[a.exe],
		expires: time.Now().Add(permitLife)}
	if force || a.windows == 0 {
		p.Method = "stop"
	}
	for _, q := range a.procs {
		p.ids = append(p.ids, q.ID)
		p.Mem += q.Mem
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return Permit{}, err
	}
	p.ID = hex.EncodeToString(b)
	for id, old := range r.permits {
		if time.Now().After(old.expires) {
			delete(r.permits, id)
		}
	}
	r.permits[p.ID] = p
	return p, nil
}

// Close carries out a permit.
func (r *Recorder) Close(permit string) (Result, error) {
	r.mu.Lock()
	p, ok := r.permits[permit]
	delete(r.permits, permit)
	r.mu.Unlock()
	if !ok || time.Now().After(p.expires) {
		return Result{}, ErrPermit
	}
	// Look again: things may have changed while the person was deciding.
	if err := r.refresh(); err != nil {
		return Result{}, err
	}
	allowed := map[proc.ID]uint64{}
	r.mu.Lock()
	if a := r.apps[p.Key]; a != nil && a.protected == "" {
		for _, q := range a.procs {
			allowed[q.ID] = q.Mem
		}
	}
	r.mu.Unlock()
	var ids []proc.ID
	for _, id := range p.ids {
		if _, ok := allowed[id]; ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return Result{Status: "closed"}, nil
	}

	var failed error
	if p.Method == "ask" {
		if err := r.sys.AskToClose(ids); err != nil && !errors.Is(err, proc.ErrGone) {
			return Result{Status: "failed", Error: err.Error()}, nil
		}
	} else {
		for _, id := range ids {
			if err := r.sys.Stop(id); err != nil && !errors.Is(err, proc.ErrGone) {
				failed = err
			}
		}
	}

	res := Result{}
	for i := 0; ; i++ {
		if err := r.refresh(); err != nil {
			return Result{}, err
		}
		r.mu.Lock()
		a := r.apps[p.Key]
		windows, running, left := 0, false, map[proc.ID]bool{}
		if a != nil {
			windows, running = a.windows, true
			for _, q := range a.procs {
				left[q.ID] = true
			}
		}
		r.mu.Unlock()
		res.Freed = 0
		original := 0
		for _, id := range ids {
			if left[id] {
				original++
			} else {
				res.Freed += allowed[id]
			}
		}
		switch {
		case !running:
			res.Status = "closed"
		case original == 0:
			res.Status = "restarted"
		case failed != nil:
			res.Status, res.Error = "failed", failed.Error()
		case windows > 0:
			res.Status = "open"
		default:
			res.Status = "background"
		}
		if res.Status == "closed" || i == 12 {
			return res, nil
		}
		r.wait(500 * time.Millisecond)
	}
}
