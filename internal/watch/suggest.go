package watch

import (
	"fmt"
	"sort"
	"time"
)

const (
	settle      = 30 * time.Second // see what an app is doing now before judging it
	idleFor     = 5 * time.Minute
	oldEnough   = 10 * time.Minute // an app's own record counts once it's this old
	unusedFor   = 30 * time.Minute
	growMinutes = 10
	roomyBelow  = 70.0 // percent of memory in use
)

// share is a part of the PC's memory, up to a limit. What's worth closing
// depends on how much there is: 60 MB matters on 2 GB, and doesn't on 32.
func share(total uint64, percent float64, most uint64) uint64 {
	return min(uint64(float64(total)*percent/100), most)
}

type AppView struct {
	Key       string
	Name      string
	CPU       float64
	Mem       uint64
	IO        float64
	Procs     int
	Windows   int
	Hung      bool
	Running   bool
	Kept      bool
	Protected string
}

type Suggestion struct {
	Key    string
	Name   string
	Mem    uint64
	Kind   string
	Reason string
	Note   string
}

func (r *Recorder) view(p AppPoint) AppView {
	v := AppView{Key: p.Key, Name: r.name(p.Key), CPU: p.CPU, Mem: p.Mem, IO: p.IO, Hung: p.Hung, Kept: r.keep[p.Key]}
	if a := r.apps[p.Key]; a != nil {
		v.Running, v.Procs, v.Windows, v.Protected = true, len(a.procs), a.windows, a.protected
	}
	return v
}

// suggestions lists apps that hold memory without earning it. Being big is never
// enough on its own: an app you're using is allowed to be big.
func (r *Recorder) suggestions() []Suggestion {
	out := []Suggestion{}
	if r.last == nil {
		return out
	}
	now, total := r.last.At, r.last.TotalMem
	idleSize := share(total, 2, 150*mb)
	unusedSize := share(total, 5, 400*mb)
	growSize := share(total, 4, 300*mb)
	for key, a := range r.apps {
		t := r.tracks[key]
		if t == nil || a.protected != "" || r.keep[key] || a.front || now.Sub(t.firstSeen) < settle {
			continue
		}
		var mem uint64
		for _, p := range a.procs {
			mem += p.Mem
		}
		s := Suggestion{Key: key, Name: a.name, Mem: mem, Note: notes[a.exe]}
		quiet := now.Sub(t.lastBusy)
		age, lazy := record(a, now)
		noWindow := now.Sub(t.lastWin)
		switch {
		case a.windows == 0 && mem >= idleSize && lazy && quiet >= settle-5*time.Second && noWindow >= settle-5*time.Second:
			s.Kind = "idle"
			s.Reason = "No window open, and it's done almost nothing since it started " + minutes(age) + " ago."
		case a.windows == 0 && mem >= idleSize && quiet >= idleFor && noWindow >= idleFor:
			s.Kind = "idle"
			s.Reason = "No window open, and it's done almost nothing for " + minutes(quiet) + "."
		case mem >= unusedSize && quiet >= idleFor && now.Sub(t.lastFront) >= unusedFor:
			s.Kind = "unused"
			s.Reason = "It's open, but you haven't used it for " + minutes(now.Sub(t.lastFront)) + "."
		case growing(t.mem, growSize):
			s.Kind = "growing"
			s.Reason = fmt.Sprintf("It grew from %s to %s in %d minutes. Closing and reopening it usually fixes that.",
				size(float64(t.mem[len(t.mem)-growMinutes])), size(float64(mem)), growMinutes-1)
		default:
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mem > out[j].Mem })
	return out
}

// record looks at an app's whole life, which Windows has kept since before we
// were watching. It's how a background app can be judged in seconds.
func record(a *app, now time.Time) (age time.Duration, lazy bool) {
	var used int64
	for _, p := range a.procs {
		used += p.CPU
		// Windows counts in 100 ns steps from 1601. Anything tiny isn't a real date.
		if p.Created > 1e17 {
			age = max(age, now.Sub(time.Unix(0, (p.Created-116444736000000000)*100)))
		}
	}
	busy := time.Duration(used * 100)
	return age, age >= oldEnough && busy < age/100
}

// growing spots a leak: memory that climbs steadily, not a one-off jump from
// opening something large.
func growing(mem []uint64, by uint64) bool {
	if len(mem) < growMinutes {
		return false
	}
	m := mem[len(mem)-growMinutes:]
	first, last := m[0], m[len(m)-1]
	if last < first+by || float64(last) < 1.15*float64(first) {
		return false
	}
	ups := 0
	for i := 1; i < len(m); i++ {
		if m[i] > m[i-1] {
			ups++
		}
	}
	return ups >= 7
}

func minutes(d time.Duration) string {
	m := int(d.Minutes())
	if m >= 48*60 {
		return fmt.Sprintf("%d days", m/60/24)
	}
	if m >= 120 {
		return fmt.Sprintf("%d hours", m/60)
	}
	return fmt.Sprintf("%d minutes", m)
}

type PointView struct {
	T    int64
	CPU  float64
	Mem  float64
	IO   float64
	Disk float64
	Gap  bool
}

type MomentView struct {
	Start   int64
	End     int64
	Marked  bool
	Ongoing bool
}

type State struct {
	Now         int64
	Started     int64
	Settled     bool // watched long enough to suggest anything
	Roomy       bool // so much is free that closing apps won't help
	TotalMem    uint64
	FreeMem     uint64
	Points      []PointView
	Moments     []MomentView
	Suggestions []Suggestion
	OwnMem      uint64
	Kept        []Culprit
}

func (r *Recorder) State(since time.Time) State {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := State{Points: []PointView{}, Moments: []MomentView{}, Suggestions: r.suggestions(), Kept: []Culprit{}}
	if r.last == nil {
		return st
	}
	st.Now, st.Started = r.last.At.UnixMilli(), r.started.UnixMilli()
	st.Settled = r.last.At.Sub(r.started) >= settle
	st.TotalMem, st.FreeMem = r.last.TotalMem, r.last.FreeMem
	st.Roomy = float64(st.TotalMem-st.FreeMem) < roomyBelow/100*float64(st.TotalMem)
	for _, s := range r.samples {
		if s.At.UnixMilli() > since.UnixMilli() {
			st.Points = append(st.Points, PointView{s.At.UnixMilli(), s.CPU, s.Mem, s.IO, s.Disk, s.Gap})
		}
	}
	for _, m := range r.moments {
		if len(r.samples) > 0 && !m.End.Before(r.samples[0].At) {
			st.Moments = append(st.Moments, MomentView{m.Start.UnixMilli(), m.End.UnixMilli(), m.Marked, m.Ongoing})
		}
	}
	for _, p := range r.last.Procs {
		if p.PID == r.last.Self {
			st.OwnMem = p.Mem
		}
	}
	for k := range r.keep {
		st.Kept = append(st.Kept, Culprit{Key: k, Name: r.name(k)})
	}
	sort.Slice(st.Kept, func(i, j int) bool { return st.Kept[i].Name < st.Kept[j].Name })
	return st
}
