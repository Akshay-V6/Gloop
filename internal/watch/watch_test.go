package watch

import (
	"strings"
	"testing"
	"time"

	"github.com/Akshay-V6/gloop/internal/proc"
)

const gb = 1 << 30

// pc is a computer the tests can script.
type pc struct {
	snap      proc.Snapshot
	polite    bool // apps close when asked
	asked     []proc.ID
	stopped   []proc.ID
	respawnAs int64
}

func newPC(procs ...proc.Process) *pc {
	for i := range procs {
		if procs[i].Session == 0 {
			procs[i].Session = 1
		}
		if procs[i].Created == 0 {
			procs[i].Created = 10
		}
	}
	return &pc{snap: proc.Snapshot{At: time.Unix(1e9, 0), Procs: procs, TotalMem: 16 * gb, FreeMem: 8 * gb,
		Cores: 4, Self: 99, Session: 1, WindowsDir: `C:\Windows`}}
}

func (c *pc) Read() (*proc.Snapshot, error) {
	s := c.snap
	s.Procs = append([]proc.Process(nil), c.snap.Procs...)
	return &s, nil
}
func (c *pc) remove(id proc.ID) {
	var left []proc.Process
	for _, p := range c.snap.Procs {
		if p.ID != id {
			left = append(left, p)
		} else if c.respawnAs != 0 {
			p.Created = c.respawnAs
			left = append(left, p)
		}
	}
	c.snap.Procs = left
}
func (c *pc) AskToClose(ids []proc.ID) error {
	c.asked = append(c.asked, ids...)
	if c.polite {
		for _, id := range ids {
			c.remove(id)
		}
		c.snap.Windows = nil
	}
	return nil
}
func (c *pc) Stop(id proc.ID) error {
	c.stopped = append(c.stopped, id)
	c.remove(id)
	return nil
}

// step moves time on with the processor a given percent busy.
func (c *pc) step(d time.Duration, busy float64) {
	c.snap.At = c.snap.At.Add(d)
	total := d.Seconds() * 1e7 * float64(c.snap.Cores)
	c.snap.Busy += uint64(total * busy / 100)
	c.snap.Idle += uint64(total * (1 - busy/100))
}

func run(r *Recorder, c *pc, d time.Duration, busy float64, each func()) {
	for t := time.Duration(0); t < d; t += 2 * time.Second {
		c.step(2*time.Second, busy)
		if each != nil {
			each()
		}
		r.Tick()
	}
}

func recorder(c *pc) *Recorder {
	r := New(c, nil)
	r.wait = func(time.Duration) {}
	r.Tick()
	return r
}

func user(pid uint32, name string, mem uint64) proc.Process {
	return proc.Process{ID: proc.ID{PID: pid}, Name: name, Path: `C:\Apps\` + name, Mem: mem}
}

const chat = `c:\apps\chat.exe`

func TestSuggestsIdleBackgroundAppsOnlyAfterWatching(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	run(r, c, 4*time.Minute, 1, nil)
	if got := r.State(time.Time{}).Suggestions; len(got) != 0 {
		t.Fatalf("suggested too early: %+v", got)
	}
	run(r, c, 2*time.Minute, 1, nil)
	got := r.State(time.Time{}).Suggestions
	if len(got) != 1 || got[0].Kind != "idle" || got[0].Key != chat {
		t.Fatalf("got %+v", got)
	}
}

// since gives a process a start time, and the processor time it has used.
func since(c *pc, ago, busy time.Duration) {
	c.snap.Procs[0].Created = c.snap.At.Add(-ago).UnixNano()/100 + 116444736000000000
	c.snap.Procs[0].CPU = int64(busy / 100)
}

func TestAnAppsOwnRecordGivesAnswersInSeconds(t *testing.T) {
	for name, c := range map[string]struct {
		ago, busy time.Duration
		want      int
	}{
		"idle for hours":   {3 * time.Hour, 20 * time.Second, 1},
		"busy earlier":     {3 * time.Hour, 20 * time.Minute, 0},
		"only just opened": {time.Minute, 0, 0},
	} {
		p := newPC(user(1000, "chat.exe", gb))
		since(p, c.ago, c.busy)
		r := recorder(p)
		run(r, p, 10*time.Second, 1, nil)
		if n := len(r.State(time.Time{}).Suggestions); n != 0 {
			t.Errorf("%s: suggested after 10 seconds", name)
		}
		run(r, p, 24*time.Second, 1, nil)
		if n := len(r.State(time.Time{}).Suggestions); n != c.want {
			t.Errorf("%s: got %d suggestions, want %d", name, n, c.want)
		}
	}
}

func TestLeavesAloneWhatIsInUse(t *testing.T) {
	cases := map[string]func(c *pc){
		"using the processor": func(c *pc) { c.snap.Procs[0].CPU += 1e6 }, // 5% of a core
		"downloading":         func(c *pc) { c.snap.Procs[0].IO += 8 * mb },
		"in front":            func(c *pc) { c.snap.Windows = []proc.Window{{PID: 1000}}; c.snap.Foreground = 1000 },
		"small":               func(c *pc) { c.snap.Procs[0].Mem = 50 * mb },
		"window seen lately":  func(c *pc) { c.snap.Windows = []proc.Window{{PID: 1000}} },
	}
	for name, each := range cases {
		c := newPC(user(1000, "chat.exe", gb))
		since(c, 9*time.Hour, 0)
		r := recorder(c)
		run(r, c, 20*time.Minute, 5, func() { each(c) })
		if got := r.State(time.Time{}).Suggestions; len(got) != 0 {
			t.Errorf("%s: suggested %+v", name, got)
		}
	}
}

func TestSuggestsUnusedAndGrowingApps(t *testing.T) {
	c := newPC(user(1000, "photo.exe", gb), user(1100, "notes.exe", gb))
	c.snap.Windows = []proc.Window{{PID: 1000}, {PID: 1100}}
	r := recorder(c)
	run(r, c, 31*time.Minute, 5, func() {
		c.snap.Procs[1].Mem += 2 * mb // 60 MB a minute
		c.snap.Procs[1].CPU += 1e6
	})
	kinds := map[string]string{}
	for _, s := range r.State(time.Time{}).Suggestions {
		kinds[s.Name] = s.Kind
	}
	if kinds["photo"] != "unused" || kinds["notes"] != "growing" {
		t.Fatalf("got %v", kinds)
	}
}

func TestOneJumpIsNotALeak(t *testing.T) {
	m := []uint64{gb, gb, gb, gb, gb, gb, gb, 3 * gb, 3 * gb, 3 * gb}
	if growing(m, 300*mb) {
		t.Fatal("opening one big file looked like a leak")
	}
}

func TestSleepDoesNotCountAsIdle(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	run(r, c, time.Minute, 1, nil)
	c.step(8*time.Hour, 0)
	r.Tick()
	st := r.State(time.Time{})
	if len(st.Suggestions) != 0 || st.Settled {
		t.Fatalf("judged apps on time spent asleep: %+v", st.Suggestions)
	}
}

func TestKeepStopsSuggestions(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	run(r, c, 6*time.Minute, 1, nil)
	r.SetKeep(chat, true)
	if got := r.State(time.Time{}).Suggestions; len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestFindsWhatFilledTheProcessor(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb), user(1100, "export.exe", gb))
	r := recorder(c)
	run(r, c, time.Minute, 5, nil)
	run(r, c, 30*time.Second, 95, func() { c.snap.Procs[1].CPU += int64(0.9 * 2 * 4 * 1e7) })
	busy := c.snap.At.Add(-15 * time.Second)
	run(r, c, time.Minute, 5, nil)

	st := r.State(time.Time{})
	if len(st.Moments) != 1 || st.Moments[0].Ongoing {
		t.Fatalf("moments: %+v", st.Moments)
	}
	d, _ := r.Explain(busy)
	if len(d.Causes) != 1 || d.Causes[0].Kind != "cpu" || d.Causes[0].Apps[0].Name != "export" || d.Causes[0].Apps[0].Amount != "90%" {
		t.Fatalf("causes: %+v", d.Causes)
	}
	if d, _ := r.Explain(c.snap.At); len(d.Causes) != 0 {
		t.Fatalf("blamed something while calm: %+v", d.Causes)
	}
}

func TestExplainsFullMemoryAndStuckWindows(t *testing.T) {
	c := newPC(user(1000, "browser.exe", 9*gb))
	c.snap.FreeMem = gb / 2
	c.snap.Windows = []proc.Window{{PID: 1000, Hung: true}}
	r := recorder(c)
	run(r, c, 20*time.Second, 5, nil)
	d, _ := r.Explain(c.snap.At)
	if len(d.Causes) != 2 || d.Causes[0].Kind != "hung" || d.Causes[1].Kind != "memory" {
		t.Fatalf("got %+v", d.Causes)
	}
}

func TestMarkKeepsAnOngoingMomentOpen(t *testing.T) {
	c := newPC(user(1000, "browser.exe", gb))
	r := recorder(c)
	run(r, c, 20*time.Second, 99, nil)
	r.Mark()
	run(r, c, 30*time.Second, 1, nil)
	m := r.State(time.Time{}).Moments
	if len(m) != 2 || !m[0].Marked || m[1].Ongoing {
		t.Fatalf("got %+v", m)
	}
}

func TestNeverClosesProtectedApps(t *testing.T) {
	service := user(1, "db.exe", gb)
	other := user(2, "game.exe", gb)
	other.Session = 2
	unknown := proc.Process{ID: proc.ID{PID: 3}, Name: "guard.exe"}
	explorer := proc.Process{ID: proc.ID{PID: 5}, Name: "explorer.exe", Path: `C:\WINDOWS\explorer.exe`}
	c := newPC(other, unknown, explorer, user(99, "me.exe", gb), user(6, "VirtualBoxVM.exe", gb))
	service.Created = 10 // session 0 is where Windows runs its services
	c.snap.Procs = append(c.snap.Procs, service)
	r := recorder(c)
	for _, key := range []string{`c:\apps\db.exe`, `c:\apps\game.exe`, "guard.exe", `c:\windows\explorer.exe`,
		`c:\apps\me.exe`, `c:\apps\virtualboxvm.exe`} {
		if _, err := r.Plan(key, true); err == nil || err == ErrNotRunning {
			t.Errorf("%s: got %v", key, err)
		}
	}
	// A folder that merely starts with the same letters isn't Windows.
	if protection(proc.Process{ID: proc.ID{PID: 9}, Session: 1, Path: `C:\WindowsTools\x.exe`}, &c.snap) != "" {
		t.Error("protected a normal app")
	}
}

func TestPlainNamesOnlyForTheRealThing(t *testing.T) {
	real := proc.Process{ID: proc.ID{PID: 10}, Name: "svchost.exe", Path: `C:\Windows\System32\svchost.exe`}
	fake := user(20, "svchost.exe", gb)
	c := newPC(real, fake)
	apps := group(&c.snap)
	if a := apps[`c:\windows\system32\svchost.exe`]; a.name != "Windows services" || a.protected == "" {
		t.Errorf("real: %+v", a)
	}
	if a := apps[`c:\apps\svchost.exe`]; a.name != "svchost" || a.protected != "" {
		t.Errorf("fake: %+v", a)
	}
}

func TestPermitWorksOnce(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	p, err := r.Plan(chat, false)
	if err != nil || p.Method != "stop" {
		t.Fatalf("%+v %v", p, err)
	}
	if len(c.stopped) != 0 {
		t.Fatal("closed something before getting a yes")
	}
	res, err := r.Close(p.ID)
	if err != nil || res.Status != "closed" || res.Freed != gb {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := r.Close(p.ID); err != ErrPermit {
		t.Fatalf("used twice: %v", err)
	}
	if _, err := r.Close("made-up"); err != ErrPermit {
		t.Fatalf("accepted a made-up permit: %v", err)
	}
}

func TestPermitRunsOut(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	p, _ := r.Plan(chat, false)
	p.expires = time.Now().Add(-time.Second)
	r.permits[p.ID] = p
	if _, err := r.Close(p.ID); err != ErrPermit || len(c.stopped) != 0 {
		t.Fatalf("%v, stopped %v", err, c.stopped)
	}
}

func TestPermitIgnoresAReusedProcessNumber(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	p, _ := r.Plan(chat, false)
	c.snap.Procs[0].Created = 77 // the same number now belongs to a newer process
	if _, err := r.Close(p.ID); err != nil || len(c.stopped) != 0 {
		t.Fatalf("%v, stopped %v", err, c.stopped)
	}
}

func TestAskingNeverTurnsIntoForcing(t *testing.T) {
	c := newPC(user(1000, "photo.exe", gb))
	c.snap.Windows = []proc.Window{{PID: 1000}}
	r := recorder(c)
	p, _ := r.Plan(`c:\apps\photo.exe`, false)
	res, err := r.Close(p.ID)
	if err != nil || p.Method != "ask" || res.Status != "open" || len(c.asked) != 1 || len(c.stopped) != 0 {
		t.Fatalf("%+v %+v %v", p, res, err)
	}
	c.polite = true
	p, _ = r.Plan(`c:\apps\photo.exe`, false)
	if res, _ := r.Close(p.ID); res.Status != "closed" {
		t.Fatalf("%+v", res)
	}
}

func TestNoticesAnAppThatRestarts(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	c.respawnAs = 500
	r := recorder(c)
	p, _ := r.Plan(chat, false)
	if res, _ := r.Close(p.ID); res.Status != "restarted" {
		t.Fatalf("%+v", res)
	}
}

func TestWebViewsBelongToTheirApp(t *testing.T) {
	view := proc.Process{ID: proc.ID{PID: 20, Created: 30}, Parent: 10, Name: "msedgewebview2.exe", Path: `C:\Edge\msedgewebview2.exe`, Mem: gb}
	child := view
	child.PID, child.Parent, child.Created = 21, 20, 31
	mail := user(10, "mail.exe", gb)
	c := newPC(mail, view, child)
	a := group(&c.snap)[`c:\apps\mail.exe`]
	if a == nil || len(a.procs) != 3 {
		t.Fatalf("got %+v", a)
	}
	c.snap.Procs[0].Created = 99 // "parent" is newer, so it only reused the number
	if a := group(&c.snap)[`c:\apps\mail.exe`]; len(a.procs) != 1 {
		t.Fatalf("got %+v", a)
	}
}

func TestHistoryIsLimited(t *testing.T) {
	c := newPC(user(1000, "chat.exe", gb))
	r := recorder(c)
	run(r, c, 90*time.Minute, 5, nil)
	if n := len(r.samples); n < 1790 || n > 1801 {
		t.Fatalf("%d samples", n)
	}
	if !strings.HasPrefix(r.name(chat), "chat") {
		t.Fatal(r.name(chat))
	}
}

func TestSmallAppsMatterOnSmallPCs(t *testing.T) {
	for total, want := range map[uint64]int{2 * gb: 1, 16 * gb: 0} {
		c := newPC(user(1000, "chat.exe", 60*mb))
		c.snap.TotalMem, c.snap.FreeMem = total, total/8
		since(c, 3*time.Hour, 0)
		r := recorder(c)
		run(r, c, 40*time.Second, 1, nil)
		if n := len(r.State(time.Time{}).Suggestions); n != want {
			t.Errorf("%d GB: got %d suggestions, want %d", total/gb, n, want)
		}
	}
}

func TestBlamesABusyDisk(t *testing.T) {
	c := newPC(user(1000, "backup.exe", gb))
	c.snap.DiskClock, c.snap.DiskIdle = 1, 1
	r := recorder(c)
	run(r, c, 20*time.Second, 5, func() {
		c.snap.DiskClock += 2e7 // two seconds
		c.snap.DiskIdle += 1e6
		c.snap.Procs[0].IO += 4 * mb // slow, but it's all a hard disk can do
	})
	d, _ := r.Explain(c.snap.At)
	if len(d.Causes) != 1 || d.Causes[0].Title != "The disk is 95% busy" || d.Causes[0].Apps[0].Name != "backup" {
		t.Fatalf("got %+v", d.Causes)
	}
}

func TestFullButCalmMemoryIsFine(t *testing.T) {
	c := newPC(user(1000, "browser.exe", gb))
	c.snap.TotalMem, c.snap.FreeMem = 4*gb, 4*gb*8/100
	r := recorder(c)
	run(r, c, time.Minute, 5, nil)
	if m := r.State(time.Time{}).Moments; len(m) != 0 {
		t.Fatalf("called 92%% slow with nothing waiting: %+v", m)
	}
}

// BenchmarkReading is the cost of one reading on a PC with 250 processes.
func BenchmarkReading(b *testing.B) {
	var ps []proc.Process
	for i := uint32(0); i < 250; i++ {
		ps = append(ps, user(1000+i*4, "app"+string(rune('a'+i%60))+".exe", uint64(i)*mb))
	}
	c := newPC(ps...)
	r := recorder(c)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c.step(2*time.Second, 10)
		r.Tick()
	}
}
