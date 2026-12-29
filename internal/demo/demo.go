// Package demo is a made-up computer with made-up apps, for trying the
// dashboard without touching real programs.
package demo

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Akshay-V6/gloop/internal/proc"
)

const (
	gb    = 1 << 30
	cores = 8
	past  = 50 * time.Minute
)

type fake struct {
	title, exe string
	procs      int
	windows    int
	windowsApp bool
	mem        func(m float64) float64 // GB, m minutes from now (negative is the past)
	cpu        func(m float64) float64 // percent
	io         func(m float64) float64 // MB/s
	pid        uint32
	gone       bool
	stubborn   bool // asks to save when closed politely
}

type Computer struct {
	mu         sync.Mutex
	apps       []*fake
	born       time.Time
	at         time.Time
	cpu        map[uint32]float64
	io         map[uint32]float64
	idle, busy float64
	faults     float64
	diskIdle   float64
}

func flat(v float64) func(float64) float64 { return func(float64) float64 { return v } }

func wobble(v, by float64) func(float64) float64 {
	return func(m float64) float64 {
		return math.Max(0, v+by*(math.Sin(m*7.3)+0.6*math.Sin(m*23.1)+0.4*math.Sin(m*61)))
	}
}

func during(from, to, on float64, rest func(float64) float64) func(float64) float64 {
	return func(m float64) float64 {
		if m >= from && m < to {
			return on + rest(m)
		}
		return rest(m)
	}
}

func New() *Computer {
	c := &Computer{born: time.Now(), cpu: map[uint32]float64{}, io: map[uint32]float64{}}
	c.apps = []*fake{
		{title: "Fern Browser", exe: `C:\Apps\fern.exe`, procs: 14, windows: 2, mem: during(-16, -11, 1.5, wobble(3.1, .05)), cpu: wobble(5, 2), io: wobble(1.2, .8)},
		{title: "Code Bench", exe: `C:\Apps\codebench.exe`, procs: 6, windows: 1, mem: wobble(1.4, .02), cpu: wobble(4, 2), io: wobble(.6, .4)},
		{title: "Pixel Loft", exe: `C:\Apps\pixelloft.exe`, procs: 2, windows: 1, mem: flat(1.9), cpu: flat(.02), io: flat(0), stubborn: true},
		{title: "Chatterbox", exe: `C:\Apps\chatterbox.exe`, procs: 5, mem: flat(.62), cpu: flat(.03), io: flat(.01)},
		{title: "Game Dock", exe: `C:\Apps\gamedock.exe`, procs: 7, mem: flat(.81), cpu: flat(.05), io: flat(.02)},
		{title: "Note Nest", exe: `C:\Apps\notenest.exe`, procs: 1, windows: 1, mem: func(m float64) float64 { return math.Min(2.4, .35+math.Max(0, m+26)*.045) }, cpu: wobble(.6, .2), io: flat(.02)},
		{title: "Video Export", exe: `C:\Apps\videoexport.exe`, procs: 1, windows: 1, mem: during(-34, -31, 1.1, flat(.2)), cpu: during(-34, -31, 78, flat(.4)), io: during(-34, -31, 40, flat(.2))},
		{title: "Backup Buddy", exe: `C:\Apps\backupbuddy.exe`, procs: 1, mem: flat(.12), cpu: during(-16, -11, 6, flat(.1)), io: during(-16, -11, 120, flat(0))},
		{title: "Desktop Window Manager", exe: `C:\Windows\System32\dwm.exe`, procs: 1, windowsApp: true, mem: flat(.18), cpu: wobble(1.5, .5), io: flat(0)},
		{title: "Windows Explorer", exe: `C:\Windows\explorer.exe`, procs: 1, windows: 1, windowsApp: true, mem: flat(.16), cpu: wobble(.3, .2), io: flat(.02)},
	}
	pid := uint32(1000)
	for _, a := range c.apps {
		a.pid = pid
		pid += 100
	}
	c.at = c.born.Add(-past)
	return c
}

// Past plays the story so far, so there is something to rewind to.
func (c *Computer) Past(add func(*proc.Snapshot)) {
	for t := c.born.Add(-past); t.Before(c.born); t = t.Add(2 * time.Second) {
		add(c.readAt(t))
	}
}

func (c *Computer) Read() (*proc.Snapshot, error) { return c.readAt(time.Now()), nil }

func (c *Computer) readAt(t time.Time) *proc.Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := t.Sub(c.born).Minutes()
	dt := math.Max(0, t.Sub(c.at).Seconds())
	c.at = t
	s := &proc.Snapshot{At: t, TotalMem: 16 * gb, Cores: cores, Self: 1, Session: 1, WindowsDir: `C:\Windows`}
	used, total := 4.1, 0.0
	for _, a := range c.apps {
		if a.gone {
			continue
		}
		mem, cpu, io := a.mem(m), a.cpu(m), a.io(m)
		used += mem
		total += cpu
		c.cpu[a.pid] += cpu / 100 * cores * dt * 1e7
		c.io[a.pid] += io * (1 << 20) * dt
		for i := 0; i < a.procs; i++ {
			p := proc.Process{ID: proc.ID{PID: a.pid + uint32(i), Created: c.born.Add(-3*time.Hour).UnixNano()/100 + 116444736000000000}, Session: 1,
				Name: a.exe[strings.LastIndex(a.exe, `\`)+1:], Path: a.exe, Title: a.title,
				Mem: uint64(mem / float64(a.procs) * gb)}
			if i == 0 {
				p.CPU, p.IO = int64(c.cpu[a.pid]), uint64(c.io[a.pid])
			}
			s.Procs = append(s.Procs, p)
		}
		for i := 0; i < a.windows; i++ {
			s.Windows = append(s.Windows, proc.Window{Handle: uintptr(a.pid) + uintptr(i), PID: a.pid})
		}
	}
	disk := .04
	if m >= -16 && m < -11 {
		c.faults += 900 * dt
		disk = .97
	} else if m >= -34 && m < -31 {
		disk = .35
	}
	c.diskIdle += (1 - disk) * dt * 1e7
	s.DiskIdle, s.DiskClock = uint64(c.diskIdle), uint64(t.Sub(c.born.Add(-past)).Seconds()*1e7)+1
	if len(s.Procs) > 0 {
		s.Procs[0].Faults = uint32(c.faults)
	}
	s.Foreground = 1100
	if m < -2 {
		s.Foreground = 1000
	}
	if m < -44 {
		s.Foreground = 1200 // the last time Pixel Loft was used
	}
	total = math.Min(97, total+2)
	c.busy += total / 100 * cores * dt * 1e7
	c.idle += (1 - total/100) * cores * dt * 1e7
	s.Busy, s.Idle = uint64(c.busy), uint64(c.idle)
	s.FreeMem = uint64(math.Max(.3, 16-used) * gb)
	return s
}

func (c *Computer) AskToClose(ids []proc.ID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.apps {
		for _, id := range ids {
			if id.PID == a.pid && !a.stubborn {
				a.gone = true
			}
		}
	}
	return nil
}

func (c *Computer) Stop(id proc.ID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.apps {
		if id.PID == a.pid {
			a.gone = true
		}
	}
	return nil
}
