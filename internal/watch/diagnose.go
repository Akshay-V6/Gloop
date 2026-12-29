package watch

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// These limits are where a typical PC starts to feel slow. They are guesses
// from experience, not measurements, so they live together and are easy to change.
const (
	memFull     = 95.0     // percent
	memTight    = 80.0     // percent, slow only if Windows is also swapping
	faultsHigh  = 300.0    // waits for the disk each second, which a hard disk can't keep up with
	cpuFull     = 85.0     // percent
	diskFull    = 90.0     // percent of the time
	diskBusy    = 150 * mb // bytes a second, used only when the percentage isn't known
	oneCoreFull = 90.0     // percent of a single core
)

func memorySlow(s Sample) bool {
	return s.Mem >= memFull || (s.Mem >= memTight && s.Faults >= faultsHigh)
}

func diskSlow(s Sample) bool {
	return s.Disk >= diskFull || (s.Disk < 0 && s.IO >= diskBusy)
}

func isSlow(s Sample) bool {
	if memorySlow(s) || s.CPU >= cpuFull || diskSlow(s) {
		return true
	}
	for _, a := range s.Apps {
		if a.Hung {
			return true
		}
	}
	return false
}

type Culprit struct {
	Key    string
	Name   string
	Amount string
}

type Cause struct {
	Kind   string
	Title  string
	Detail string
	Apps   []Culprit
}

type Diagnosis struct {
	At     int64
	Causes []Cause
	Apps   []AppView
	CPU    float64
	Mem    float64
	IO     float64
}

// Explain says what was going on around a time, averaged over about ten seconds
// so that one odd reading can't point the finger at the wrong app.
func (r *Recorder) Explain(at time.Time) (Diagnosis, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.samples) == 0 {
		return Diagnosis{}, false
	}
	n := len(r.samples)
	i := sort.Search(n, func(i int) bool { return !r.samples[i].At.Before(at) })
	if i == n || (i > 0 && at.Sub(r.samples[i-1].At) < r.samples[i].At.Sub(at)) {
		i = max(0, i-1)
	}
	mid := r.samples[i]
	var sum Sample
	apps := map[string]*AppPoint{}
	count := 0.0
	for _, s := range r.samples[max(0, i-3):min(n, i+3)] {
		if d := s.At.Sub(mid.At); d > 8*time.Second || d < -8*time.Second {
			continue
		}
		count++
		sum.CPU += s.CPU
		sum.Mem += s.Mem
		sum.IO += s.IO
		sum.Disk += s.Disk
		sum.Faults += s.Faults
		for _, a := range s.Apps {
			t := apps[a.Key]
			if t == nil {
				t = &AppPoint{Key: a.Key}
				apps[a.Key] = t
			}
			t.CPU += a.CPU
			t.IO += a.IO
			t.Mem = max(t.Mem, a.Mem)
			t.Hung = t.Hung || a.Hung
		}
	}
	avg := Sample{CPU: sum.CPU / count, Mem: sum.Mem / count, IO: sum.IO / count, Disk: sum.Disk / count, Faults: sum.Faults / count}
	for _, a := range apps {
		a.CPU /= count
		a.IO /= count
		avg.Apps = append(avg.Apps, *a)
	}
	d := Diagnosis{At: mid.At.UnixMilli(), CPU: avg.CPU, Mem: avg.Mem, IO: avg.IO, Causes: r.causes(avg, i >= n-2)}
	for _, a := range avg.Apps {
		d.Apps = append(d.Apps, r.view(a))
	}
	sort.Slice(d.Apps, func(i, j int) bool { return d.Apps[i].Mem > d.Apps[j].Mem })
	return d, true
}

func (r *Recorder) causes(s Sample, live bool) []Cause {
	say := func(now, then string) string {
		if live {
			return now
		}
		return then
	}
	out := []Cause{}
	var hung []Culprit
	for _, a := range s.Apps {
		if a.Hung {
			hung = append(hung, Culprit{a.Key, r.name(a.Key), "not responding"})
		}
	}
	if len(hung) > 0 {
		out = append(out, Cause{"hung", hung[0].Name + say(" isn't responding", " stopped responding"),
			say("Its window is stuck. It may recover if you give it a minute.", "Its window was stuck."), hung})
	}
	if memorySlow(s) {
		detail := "When little is left, Windows moves things to the disk, which is much slower."
		if s.Faults >= faultsHigh {
			detail = fmt.Sprintf(say("Apps have", "Apps had")+" to wait for the disk about %.0f times a second to get their own memory back.", s.Faults)
		}
		out = append(out, Cause{"memory", fmt.Sprintf("Memory %s %.0f%% full", say("is", "was"), s.Mem), detail,
			r.top(s, func(a AppPoint) float64 { return float64(a.Mem) }, func(a AppPoint) string { return size(float64(a.Mem)) })})
	}
	if s.CPU >= cpuFull {
		out = append(out, Cause{"cpu", fmt.Sprintf("The processor %s %.0f%% busy", say("is", "was"), s.CPU),
			say("Everything has", "Everything had") + " to wait its turn.",
			r.top(s, func(a AppPoint) float64 { return a.CPU }, func(a AppPoint) string { return fmt.Sprintf("%.0f%%", a.CPU) })})
	}
	if diskSlow(s) {
		title := say("Apps are", "Apps were") + " moving " + size(s.IO) + " a second"
		if s.Disk >= 0 {
			title = fmt.Sprintf("The disk %s %.0f%% busy", say("is", "was"), s.Disk)
		}
		out = append(out, Cause{"disk", title,
			"Heavy reading and writing slows down opening apps and files, most of all on a hard disk.",
			r.top(s, func(a AppPoint) float64 { return a.IO }, func(a AppPoint) string { return size(a.IO) + "/s" })})
	}
	if len(out) == 0 && r.last != nil && r.last.Cores > 1 {
		for _, a := range s.Apps {
			if a.CPU*float64(r.last.Cores) >= oneCoreFull {
				out = append(out, Cause{"core", r.name(a.Key) + say(" is keeping", " kept") + " one processor core fully busy",
					say("That app may feel slow, but the rest of the PC has room.", "That app may have felt slow, but the rest of the PC had room."),
					[]Culprit{{a.Key, r.name(a.Key), fmt.Sprintf("%.0f%%", a.CPU)}}})
				break
			}
		}
	}
	return out
}

func (r *Recorder) top(s Sample, by func(AppPoint) float64, show func(AppPoint) string) []Culprit {
	apps := append([]AppPoint(nil), s.Apps...)
	sort.Slice(apps, func(i, j int) bool { return by(apps[i]) > by(apps[j]) })
	var out []Culprit
	for _, a := range apps {
		if len(out) == 3 || by(a) <= 0 || (len(out) > 0 && by(a) < by(apps[0])/10) {
			break
		}
		out = append(out, Culprit{a.Key, r.name(a.Key), show(a)})
	}
	return out
}

func (r *Recorder) name(key string) string {
	if t := r.tracks[key]; t != nil {
		return t.name
	}
	return key[strings.LastIndex(key, `\`)+1:]
}

func size(b float64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", b/(1<<30))
	case b >= mb:
		return fmt.Sprintf("%.0f MB", b/mb)
	}
	return fmt.Sprintf("%.0f KB", b/1024)
}
