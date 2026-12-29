// Package watch remembers what the computer was doing, works out why it was
// slow, and decides what is safe and worthwhile to close.
package watch

import (
	"math"
	"sort"
	"sync"
	"time"

	"github.com/Akshay-V6/gloop/internal/proc"
)

const (
	history = time.Hour
	longGap = 20 * time.Second // the PC was asleep
	mb      = 1 << 20
)

type AppPoint struct {
	Key  string
	CPU  float64 // percent of the whole processor, as Task Manager shows it
	Mem  uint64
	IO   float64 // bytes a second
	Hung bool
}

type Sample struct {
	At       time.Time
	CPU, Mem float64 // percent
	IO       float64 // bytes a second
	Disk     float64 // percent of the time it was busy, or -1 if Windows won't say
	Faults   float64 // a second
	Gap      bool    // nothing is known about the time just before
	Apps     []AppPoint
}

// track is what we know about an app over time, for judging whether it's in use.
type track struct {
	name                                    string
	firstSeen, lastBusy, lastFront, lastWin time.Time
	weight                                  float64  // how much of the smoothing has filled up
	cpu, io                                 float64  // smoothed; cpu in percent of one core
	mem                                     []uint64 // one reading a minute
	memAt, seen                             time.Time
}

type Moment struct {
	Start, End time.Time
	Marked     bool // the person pressed "It's slow now"
	Ongoing    bool
}

type Recorder struct {
	mu        sync.Mutex
	reading   sync.Mutex // one reading at a time, so they arrive in order
	sys       proc.System
	samples   []Sample
	tracks    map[string]*track
	last      *proc.Snapshot
	apps      map[string]*app
	started   time.Time
	moments   []Moment
	slowSince time.Time // start of the slow readings in a row, if the last was slow
	lastSlow  time.Time
	keep      map[string]bool
	permits   map[string]Permit
	wait      func(time.Duration) // tests don't want to wait
}

func New(sys proc.System, keep []string) *Recorder {
	r := &Recorder{sys: sys, tracks: map[string]*track{}, keep: map[string]bool{},
		permits: map[string]Permit{}, wait: time.Sleep}
	for _, k := range keep {
		r.keep[k] = true
	}
	return r
}

// Tick takes one reading.
func (r *Recorder) Tick() error {
	r.reading.Lock()
	defer r.reading.Unlock()
	s, err := r.sys.Read()
	if err != nil {
		return err
	}
	r.Add(s)
	return nil
}

// refresh checks what is running this instant without adding to the history.
func (r *Recorder) refresh() error {
	r.reading.Lock()
	defer r.reading.Unlock()
	s, err := r.sys.Read()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.apps = group(s)
	r.mu.Unlock()
	return nil
}

func (r *Recorder) Add(s *proc.Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	apps := group(s)
	prev := r.last
	r.last, r.apps = s, apps
	if prev == nil {
		r.started = s.At
		r.updateTracks(s, apps, nil, 0, true)
		return
	}
	dt := s.At.Sub(prev.At).Seconds()
	if dt <= 0 {
		return
	}
	gap := s.At.Sub(prev.At) > longGap
	if gap {
		// Time asleep isn't time spent idle, so start judging again from here.
		r.started = s.At
	}

	before := make(map[proc.ID]proc.Process, len(prev.Procs))
	for _, p := range prev.Procs {
		before[p.ID] = p
	}
	now := Sample{At: s.At, Gap: gap, Disk: -1}
	if s.DiskClock > prev.DiskClock && prev.DiskClock > 0 && s.DiskIdle >= prev.DiskIdle {
		now.Disk = clamp(100 - 100*float64(s.DiskIdle-prev.DiskIdle)/float64(s.DiskClock-prev.DiskClock))
	}
	if total := float64(s.Idle-prev.Idle) + float64(s.Busy-prev.Busy); total > 0 {
		now.CPU = clamp(100 * float64(s.Busy-prev.Busy) / total)
	}
	if s.TotalMem > 0 {
		now.Mem = 100 * float64(s.TotalMem-s.FreeMem) / float64(s.TotalMem)
	}
	points := make(map[string]*AppPoint, len(apps))
	for key, a := range apps {
		pt := &AppPoint{Key: key, Hung: a.hung}
		for _, p := range a.procs {
			pt.Mem += p.Mem
			old, known := before[p.ID]
			if !known && gap {
				continue
			}
			// A new process starts from zero, so its whole total belongs to this reading.
			pt.CPU += float64(max(0, p.CPU-old.CPU)) / 1e7 / dt / float64(s.Cores) * 100
			if p.IO >= old.IO {
				pt.IO += float64(p.IO-old.IO) / dt
			}
			if p.Faults >= old.Faults {
				now.Faults += float64(p.Faults-old.Faults) / dt
			}
		}
		pt.CPU = clamp(pt.CPU)
		now.IO += pt.IO
		points[key] = pt
	}
	r.updateTracks(s, apps, points, dt, gap)
	now.Apps = busiest(points)
	r.samples = append(r.samples, now)
	old := 0
	for s.At.Sub(r.samples[old].At) > history {
		old++
	}
	if old > 0 {
		clear(r.samples[:old]) // let go of their app lists
		r.samples = r.samples[old:]
	}
	r.noticeSlow(now)
}

func (r *Recorder) updateTracks(s *proc.Snapshot, apps map[string]*app, pts map[string]*AppPoint, dt float64, reset bool) {
	for key, a := range apps {
		t := r.tracks[key]
		if t == nil || reset {
			t = &track{name: a.name, firstSeen: s.At, lastBusy: s.At, lastFront: s.At, lastWin: s.At}
			r.tracks[key] = t
		}
		t.seen = s.At
		if a.front {
			t.lastFront = s.At
		}
		if a.windows > 0 {
			t.lastWin = s.At
		}
		if p := pts[key]; p != nil {
			// Smooth over about a minute, so one blip doesn't count as being used.
			w := 1 - math.Exp(-dt/60)
			t.cpu += w * (p.CPU*float64(s.Cores) - t.cpu)
			t.io += w * (p.IO - t.io)
			t.weight += w * (1 - t.weight)
			// Dividing by the weight stops a new average from starting out too low.
			if t.cpu/t.weight > 1 || t.io/t.weight > mb {
				t.lastBusy = s.At
			}
			if s.At.Sub(t.memAt) >= time.Minute {
				t.memAt = s.At
				t.mem = append(t.mem, p.Mem)
				if len(t.mem) > 60 {
					t.mem = t.mem[1:]
				}
			}
		}
	}
	for key, t := range r.tracks {
		if s.At.Sub(t.seen) > time.Hour+time.Minute {
			delete(r.tracks, key) // long gone, and out of the timeline too
		}
	}
}

// busiest keeps only the apps that could explain a slowdown, so an hour of
// history stays small.
func busiest(points map[string]*AppPoint) []AppPoint {
	all := make([]AppPoint, 0, len(points))
	for _, p := range points {
		all = append(all, *p)
	}
	take := map[string]AppPoint{}
	top := func(n int, by func(AppPoint) float64) {
		sort.Slice(all, func(i, j int) bool { return by(all[i]) > by(all[j]) })
		for i := 0; i < n && i < len(all) && by(all[i]) > 0; i++ {
			take[all[i].Key] = all[i]
		}
	}
	top(12, func(p AppPoint) float64 { return float64(p.Mem) })
	top(8, func(p AppPoint) float64 { return p.CPU })
	top(5, func(p AppPoint) float64 { return p.IO })
	for _, p := range all {
		if p.Hung {
			take[p.Key] = p
		}
	}
	out := make([]AppPoint, 0, len(take))
	for _, p := range take {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// noticeSlow opens a moment once it has been slow for a few seconds, and closes
// it after ten calm ones.
func (r *Recorder) noticeSlow(s Sample) {
	open := len(r.moments) > 0 && r.moments[len(r.moments)-1].Ongoing
	if s.Gap && open {
		r.moments[len(r.moments)-1].Ongoing = false
		open = false
	}
	if !isSlow(s) {
		r.slowSince = time.Time{}
		if open && s.At.Sub(r.lastSlow) >= 10*time.Second {
			r.moments[len(r.moments)-1].Ongoing = false
		}
		return
	}
	if r.slowSince.IsZero() || s.Gap {
		r.slowSince = s.At
	}
	r.lastSlow = s.At
	if open {
		r.moments[len(r.moments)-1].End = s.At
	} else if s.At.Sub(r.slowSince) >= 4*time.Second {
		r.addMoment(Moment{Start: r.slowSince, End: s.At, Ongoing: true})
	}
}

func (r *Recorder) addMoment(m Moment) {
	r.moments = append(r.moments, m)
	if len(r.moments) > 50 {
		r.moments = r.moments[1:]
	}
}

// Mark records that the person felt it was slow, whatever the numbers say.
func (r *Recorder) Mark() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.samples) == 0 {
		return time.Time{}
	}
	at := r.samples[len(r.samples)-1].At
	m := Moment{Start: at.Add(-20 * time.Second), End: at, Marked: true}
	// Keep an ongoing moment last, because that is where noticeSlow looks for it.
	if n := len(r.moments); n > 0 && r.moments[n-1].Ongoing {
		open := r.moments[n-1]
		r.moments[n-1] = m
		r.addMoment(open)
	} else {
		r.addMoment(m)
	}
	return at.Add(-10 * time.Second)
}

func (r *Recorder) SetKeep(key string, on bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if on {
		r.keep[key] = true
	} else {
		delete(r.keep, key)
	}
	out := []string{}
	for k := range r.keep {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func clamp(v float64) float64 { return math.Max(0, math.Min(100, v)) }
