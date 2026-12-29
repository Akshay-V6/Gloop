package main

import (
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/Akshay-V6/gloop/internal/watch"
)

// The panel that opens from the taskbar. It is drawn by hand with what Windows
// already has, so opening it costs almost no memory.

var (
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	gdiplus  = syscall.NewLazyDLL("gdiplus.dll")
	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	showWindow        = user32.NewProc("ShowWindow")
	setWindowPos      = user32.NewProc("SetWindowPos")
	invalidate        = user32.NewProc("InvalidateRect")
	beginPaint        = user32.NewProc("BeginPaint")
	endPaint          = user32.NewProc("EndPaint")
	getDC             = user32.NewProc("GetDC")
	releaseDC         = user32.NewProc("ReleaseDC")
	fillRect          = user32.NewProc("FillRect")
	drawText          = user32.NewProc("DrawTextW")
	setTimer          = user32.NewProc("SetTimer")
	killTimer         = user32.NewProc("KillTimer")
	postMessage       = user32.NewProc("PostMessageW")
	monitorFromPoint  = user32.NewProc("MonitorFromPoint")
	getMonitorInfo    = user32.NewProc("GetMonitorInfoW")
	getDpiForWindow   = user32.NewProc("GetDpiForWindow")
	setDpiAwareness   = user32.NewProc("SetProcessDpiAwarenessContext")
	loadCursor        = user32.NewProc("LoadCursorW")
	setCursor         = user32.NewProc("SetCursor")
	createCompatDC    = gdi32.NewProc("CreateCompatibleDC")
	createCompatBmp   = gdi32.NewProc("CreateCompatibleBitmap")
	selectObject      = gdi32.NewProc("SelectObject")
	deleteObject      = gdi32.NewProc("DeleteObject")
	deleteDC          = gdi32.NewProc("DeleteDC")
	bitBlt            = gdi32.NewProc("BitBlt")
	createBrush       = gdi32.NewProc("CreateSolidBrush")
	createFont        = gdi32.NewProc("CreateFontW")
	setTextColor      = gdi32.NewProc("SetTextColor")
	setBkMode         = gdi32.NewProc("SetBkMode")
	plusStartup       = gdiplus.NewProc("GdiplusStartup")
	plusFromDC        = gdiplus.NewProc("GdipCreateFromHDC")
	plusSmooth        = gdiplus.NewProc("GdipSetSmoothingMode")
	plusPen           = gdiplus.NewProc("GdipCreatePen1")
	plusJoin          = gdiplus.NewProc("GdipSetPenLineJoin")
	plusLines         = gdiplus.NewProc("GdipDrawLines")
	plusDeletePen     = gdiplus.NewProc("GdipDeletePen")
	plusDeleteCanvas  = gdiplus.NewProc("GdipDeleteGraphics")
	dwmSetAttribute   = dwmapi.NewProc("DwmSetWindowAttribute")
	trackMouse        = user32.NewProc("TrackMouseEvent")
	getClientRect     = user32.NewProc("GetClientRect")
	regGetValue       = advapi32.NewProc("RegGetValueW")
	regSetKeyValue    = advapi32.NewProc("RegSetKeyValueW")
	regDeleteKeyValue = advapi32.NewProc("RegDeleteKeyValueW")
)

type rect struct{ L, T, R, B int32 }

func (r rect) has(x, y int32) bool { return x >= r.L && x < r.R && y >= r.T && y < r.B }

type palette struct {
	paper, card, line, ink, soft uint32
	accent, onAccent, alarm      uint32
	mem, cpu, disk               uint32 // the same three wherever they appear
	jelly, outline, band         uint32
}

var (
	dayColors = palette{
		paper: 0xe9f1ff, card: 0xffffff, line: 0xd5e0f7, ink: 0x1b2447, soft: 0x56628c,
		accent: 0xffc233, onAccent: 0x1b2447, alarm: 0xd62f45,
		mem: 0xff7088, cpu: 0xf0a000, disk: 0x2a9fe8,
		jelly: 0xffe3e8, outline: 0x1b2447, band: 0xffd9de,
	}
	nightColors = palette{
		paper: 0x161d38, card: 0x222c50, line: 0x344070, ink: 0xf4f6ff, soft: 0xa9b5dc,
		accent: 0xffc94d, onAccent: 0x1b2447, alarm: 0xff5468,
		mem: 0xff7f94, cpu: 0xffc94d, disk: 0x5cc8ff,
		jelly: 0xffe3e8, outline: 0x0d1226, band: 0x57305a,
	}
)

type button struct {
	area rect
	do   func()
}

type style int

const (
	plain style = iota
	solid
	danger
	quiet // only words
)

type flyout struct {
	rec    *watch.Recorder
	full   func()
	save   func([]string)
	window uintptr
	big    bool // the full window, not the small panel
	view

	mu       sync.Mutex
	visible  bool
	hiddenAt time.Time
	state    watch.State
	now      watch.Diagnosis
	ask      *watch.Permit // the question on screen, if any
	forced   bool          // the app was already asked nicely
	stuck    *watch.Permit // asked nicely, still open
	busy     string
	message  string
	happy    bool // something just closed, so jump
	buttons  []button
	mouse    [2]int32
	focus    int
	atTop    bool
	corner   rect // the part of the screen we may use
	left     bool

	colors palette
	scale  float64
	fonts  map[int]uintptr
	dc     uintptr
	canvas uintptr

	springs map[string]*spring
	moving  bool
	stepped time.Time
	pressed int // the button held down, or -1
	height  int32
}

var nowhere = [2]int32{-1, -1}

const (
	panelWidth = 380
	margin     = 18
)

func (f *flyout) px(v float64) int32 { return int32(math.Round(v * f.scale)) }

// refresh reads the latest numbers and repaints.
func (f *flyout) refresh() {
	f.mu.Lock()
	back, at := 10*time.Minute, time.Now()
	if f.big {
		back = time.Hour
		if !f.pinned.IsZero() {
			at = f.pinned
		}
	}
	f.mu.Unlock()
	st := f.rec.State(time.Now().Add(-back))
	d, _ := f.rec.Explain(at)
	f.mu.Lock()
	f.state, f.now = st, d
	if s := f.springFor("level", d.Mem/100); math.Abs(s.target-d.Mem/100) > .004 {
		s.target = d.Mem / 100
		f.animate()
	}
	f.mu.Unlock()
	if f.big {
		invalidate.Call(f.window, 0, 0)
	} else {
		f.resize()
	}
}

// resize fits the window to its contents.
func (f *flyout) resize() {
	screen, _, _ := getDC.Call(0)
	dc, _, _ := createCompatDC.Call(screen)
	f.mu.Lock()
	h := f.draw(dc)
	if f.height != 0 && h != f.height {
		f.springFor("slide", 0).at = 9 // a small bump when the contents change
		f.animate()
	}
	f.height = h
	f.mu.Unlock()
	deleteDC.Call(dc)
	releaseDC.Call(0, screen)
	f.place()
	invalidate.Call(f.window, 0, 0)
}

// place keeps the panel against the taskbar, plus wherever its spring is.
func (f *flyout) place() {
	f.mu.Lock()
	w, h, gap := f.px(panelWidth), f.height, f.px(12)
	slide := f.px(f.springFor("slide", 0).at)
	x, y := f.corner.R-w-gap, f.corner.B-h-gap+slide
	if f.left {
		x = f.corner.L + gap
	}
	if f.atTop {
		y = f.corner.T + gap - slide
	}
	f.mu.Unlock()
	setWindowPos.Call(f.window, ^uintptr(0), uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0x0010) // on top, without taking focus
}

func (f *flyout) toggle() {
	f.mu.Lock()
	// Clicking the icon takes focus away first, which already hid the panel.
	justHidden := time.Since(f.hiddenAt) < 300*time.Millisecond
	visible := f.visible
	f.mu.Unlock()
	if visible {
		f.hide()
	} else if !justHidden {
		f.show()
	}
}

func (f *flyout) show() {
	var at struct{ X, Y int32 }
	getCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	mon, _, _ := monitorFromPoint.Call(uintptr(uint32(at.X))|uintptr(uint32(at.Y))<<32, 2)
	info := struct {
		Size       uint32
		Whole, Use rect
		Flags      uint32
	}{Size: 40}
	getMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&info)))
	f.mu.Lock()
	f.corner = info.Use
	f.atTop = info.Use.T > info.Whole.T // the taskbar is along the top
	f.left = info.Use.L > info.Whole.L
	f.setColors()
	f.visible, f.message, f.focus, f.mouse = true, "", -1, nowhere
	if f.busy == "" {
		f.ask, f.stuck = nil, nil
	}
	f.mu.Unlock()
	// Moving to the right screen first tells us how large its text should be.
	setWindowPos.Call(f.window, ^uintptr(0), uintptr(info.Use.R-10), uintptr(info.Use.B-10), 1, 1, 0x0010)
	f.setScale()
	f.mu.Lock()
	f.height = 0
	f.springs = map[string]*spring{"slide": {at: 70, near: .3}, "pop": {near: .3}, "squash": {at: .75, target: 1}, "level": {target: f.now.Mem / 100}}
	f.mu.Unlock()
	f.refresh()
	f.mu.Lock()
	f.animate()
	f.mu.Unlock()
	f.place()
	showWindow.Call(f.window, 5)
	setForeground.Call(f.window)
	setTimer.Call(f.window, 1, 2000, 0)
}

func (f *flyout) setColors() {
	f.colors = dayColors
	if registryNumber(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, "AppsUseLightTheme", 1) == 0 {
		f.colors = nightColors
	}
}

func (f *flyout) setScale() {
	scale := 1.0
	if getDpiForWindow.Find() == nil {
		if dpi, _, _ := getDpiForWindow.Call(f.window); dpi > 0 {
			scale = float64(dpi) / 96
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if scale == f.scale {
		return
	}
	f.scale = scale
	for _, h := range f.fonts {
		deleteObject.Call(h)
	}
	f.fonts = map[int]uintptr{}
}

func (f *flyout) hide() {
	f.mu.Lock()
	if !f.visible {
		f.mu.Unlock()
		return
	}
	f.visible, f.hiddenAt, f.moving = false, time.Now(), false
	f.mu.Unlock()
	killTimer.Call(f.window, 1)
	killTimer.Call(f.window, animation)
	showWindow.Call(f.window, 0)
	go debug.FreeOSMemory() // give back what drawing used
}

// font returns text of a size, in the weight for its use. Sizes over 100 are bold.
func (f *flyout) font(size int) uintptr {
	if h := f.fonts[size]; h != 0 {
		return h
	}
	weight, px := uintptr(400), size
	if size > 100 {
		weight, px = 700, size-100
	}
	h, _, _ := createFont.Call(uintptr(-f.px(float64(px))), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(text("Segoe UI"))))
	f.fonts[size] = h
	return h
}

func bgr(c uint32) uintptr { return uintptr(c>>16&255 | c&0xff00 | c&255<<16) }

const (
	alignRight = 0x2
	middle     = 0x4 | 0x20
	oneLine    = 0x20 | 0x8000
	wrap       = 0x10
	centered   = 0x1 | 0x4 | 0x20
)

// write draws text and returns how tall it was.
func (f *flyout) write(s string, r rect, size int, color uint32, how uintptr) int32 {
	if s == "" {
		return 0
	}
	plusFlush.Call(f.canvas, 1)
	old, _, _ := selectObject.Call(f.dc, f.font(size))
	defer selectObject.Call(f.dc, old)
	setTextColor.Call(f.dc, bgr(color))
	u, _ := syscall.UTF16FromString(s)
	box := r
	h, _, _ := drawText.Call(f.dc, uintptr(unsafe.Pointer(&u[0])), ^uintptr(0), uintptr(unsafe.Pointer(&box)), how|0x800)
	return int32(h)
}

func (f *flyout) measure(s string, r rect, size int) int32 {
	old, _, _ := selectObject.Call(f.dc, f.font(size))
	defer selectObject.Call(f.dc, old)
	u, _ := syscall.UTF16FromString(s)
	box := r
	h, _, _ := drawText.Call(f.dc, uintptr(unsafe.Pointer(&u[0])), ^uintptr(0), uintptr(unsafe.Pointer(&box)), 0x400|wrap|0x800)
	return int32(h)
}

func (f *flyout) width(s string, size int) int32 {
	old, _, _ := selectObject.Call(f.dc, f.font(size))
	defer selectObject.Call(f.dc, old)
	u, _ := syscall.UTF16FromString(s)
	var box rect
	drawText.Call(f.dc, uintptr(unsafe.Pointer(&u[0])), ^uintptr(0), uintptr(unsafe.Pointer(&box)), 0x400|0x20|0x800)
	return box.R
}

func (f *flyout) block(r rect, color uint32) {
	b, _, _ := createBrush.Call(bgr(color))
	fillRect.Call(f.dc, uintptr(unsafe.Pointer(&r)), b)
	deleteObject.Call(b)
}

// button draws one ending at the right edge, and returns where it starts.
func (f *flyout) button(label string, right, top int32, kind style, do func()) int32 {
	w, h := f.width(label, 114)+f.px(28), f.px(32)
	r := rect{right - w, top, right, top + h}
	c, i := f.colors, len(f.buttons)
	fill, ink := c.line, c.ink
	switch kind {
	case solid:
		fill, ink = c.accent, c.onAccent
	case danger:
		fill, ink = c.alarm, 0xffffff
	case quiet:
		ink = c.soft
	}
	grow := f.springFor(fmt.Sprint("button", i), 0)
	if kind != quiet || i == f.focus || grow.at > .5 {
		f.cardGrown(r, 16, fill, grow.at*f.scale)
	}
	if i == f.focus {
		f.ring(rect{r.L - f.px(3), r.T - f.px(3), r.R + f.px(3), r.B + f.px(3)}, 19, c.ink, 2)
	}
	f.write(label, r, 114, ink, centered)
	f.buttons = append(f.buttons, button{r, do})
	return r.L
}

// feel moves the buttons toward how they should look: a little larger under
// the pointer, and squashed while held.
func (f *flyout) feel() {
	over := f.at(f.mouse)
	for i := range f.buttons {
		s := f.springFor(fmt.Sprint("button", i), 0)
		s.near = .1
		want := 0.0
		if i == over {
			want = 2
			if i == f.pressed {
				want = -3
			}
		}
		if want != s.target {
			s.target = want
			f.animate()
		}
	}
}

// draw paints everything and returns the height it needed.
func (f *flyout) draw(dc uintptr) int32 {
	f.startCanvas(dc)
	defer f.endCanvas()
	f.buttons = f.buttons[:0]
	w := f.px(panelWidth)
	f.block(rect{0, 0, w, 4000}, f.colors.paper)
	in := rect{f.px(margin), f.px(margin), w - f.px(margin), 4000}
	if f.asking() {
		return f.drawAsking(in)
	}
	return f.drawMain(in)
}

func (f *flyout) asking() bool { return f.busy != "" || f.ask != nil || f.stuck != nil }

func (f *flyout) drawAsking(in rect) int32 {
	c := f.colors
	bottom := in.T + f.px(64)
	f.jelly(float64(in.L+f.px(32)), float64(bottom), 60*f.scale, unsure)
	in.L += f.px(80)
	switch {
	case f.busy != "":
		in.T += f.write(f.busy, in, 122, c.ink, wrap)
		return max(in.T, bottom) + f.px(margin)
	case f.ask != nil:
		return f.drawQuestion(in)
	}
	p := *f.stuck
	in.T += f.write(p.Name+" is still open", in, 122, c.ink, wrap) + f.px(6)
	in.T += f.write("It may be waiting for you to save something, so check its window first. If it's stuck, you can force it to stop.", in, 15, c.ink, wrap) + f.px(16)
	x := f.button("Force stop…", in.R, in.T, plain, func() { f.question(p.Key, true) })
	f.button("Keep it", x-f.px(8), in.T, plain, f.back)
	return in.T + f.px(32+margin)
}

func (f *flyout) drawQuestion(in rect) int32 {
	c, p := f.colors, *f.ask
	stop := p.Method == "stop"
	n := fmt.Sprintf("%d processes", p.Procs)
	if p.Procs == 1 {
		n = "1 process"
	}
	title, yes, kind := "Close "+p.Name+"?", "Close", solid
	body := "This is the same as clicking the X on its windows. It can still ask you to save. It has " + n + " using " + size(p.Mem) + "."
	if stop {
		title, yes, kind = "Force "+p.Name+" to stop?", "Force stop", danger
		body = "This ends its " + n + " at once, using " + size(p.Mem) + ". Anything it hasn't saved is lost."
		if !f.forced {
			body = "It has no window to close, so it can only be stopped. " + body
		}
	}
	in.T += f.write(title, in, 122, c.ink, wrap) + f.px(6)
	in.T += f.write(body, in, 15, c.ink, wrap)
	if p.Note != "" {
		in.T += f.px(8)
		in.T += f.write(p.Note, in, 115, c.ink, wrap)
	}
	in.T += f.px(16)
	x := f.button(yes, in.R, in.T, kind, func() { f.close(p) })
	x = f.button("Keep it", x-f.px(8), in.T, plain, f.back)
	// For good, not only this once.
	always, on := "Never suggest", true
	if p.Kept {
		always, on = "Suggest again", false
	}
	f.button(always, x-f.px(4), in.T, quiet, func() {
		f.save(f.rec.SetKeep(p.Key, on))
		f.back()
	})
	return in.T + f.px(30+margin)
}

func (f *flyout) mood() mood {
	if len(f.now.Causes) > 0 {
		return worried
	}
	return happy
}

func (f *flyout) drawMain(in rect) int32 {
	c, st := f.colors, f.state
	title, detail := "All good. Nothing is slowing you down.", ""
	if len(f.now.Causes) > 0 {
		cause := f.now.Causes[0]
		title = cause.Title
		var who []string
		for _, a := range cause.Apps {
			who = append(who, a.Name+" "+a.Amount)
		}
		detail = strings.Join(who, ", ")
	}
	size84 := 84 * f.scale
	floor := float64(in.T) + size84
	f.jelly(float64(in.L)+size84/2, floor, size84, f.mood())
	spot := rect{in.L, in.T, in.L + int32(size84), int32(floor)}
	words := in
	words.L += int32(size84) + f.px(16)
	// Measure first, so the words sit level with the jelly.
	tall := f.measure(title, words, 121)
	if detail != "" {
		tall += f.px(3) + f.measure(detail, words, 13)
	}
	words.T += max(0, (int32(size84)-tall)/2)
	words.T += f.write(title, words, 121, c.ink, wrap)
	if detail != "" {
		words.T += f.px(3)
		words.T += f.write(detail, words, 13, c.soft, wrap)
	}
	in.T = max(int32(floor), words.T) + f.px(16)

	var last watch.PointView
	if n := len(st.Points); n > 0 {
		last = st.Points[n-1]
	}
	diskTop, diskNow, disk := diskRow(st.Points, last)
	gap := f.px(8)
	wide := (in.R - in.L - 2*gap) / 3
	for i, t := range []struct {
		name, value string
		top         float64
		color       uint32
		get         func(watch.PointView) float64
	}{
		{"Memory", fmt.Sprintf("%.0f%%", last.Mem), 100, c.mem, func(p watch.PointView) float64 { return p.Mem }},
		{"Processor", fmt.Sprintf("%.0f%%", last.CPU), 100, c.cpu, func(p watch.PointView) float64 { return p.CPU }},
		{"Disk", diskNow, diskTop, c.disk, disk},
	} {
		l := in.L + int32(i)*(wide+gap)
		f.tile(rect{l, in.T, l + wide, in.T + f.px(88)}, t.name, t.value, t.top, t.color, t.get)
	}
	in.T += f.px(88 + 18)

	in.T += f.write("Worth closing", in, 117, c.ink, oneLine) + f.px(2)
	in.T += f.write(f.advice(), in, 14, c.soft, wrap)
	for i, s := range st.Suggestions {
		if i == 3 {
			break
		}
		in.T += f.px(8)
		in.T += f.suggestion(s, in)
	}
	in.T += f.px(16)
	x := f.button("See the last hour", in.R, in.T, solid, func() { f.hide(); f.full() })
	f.button("It's slow now", x-f.px(8), in.T, plain, func() {
		f.rec.Mark()
		f.mu.Lock()
		f.message = "Marked this moment. Open the last hour to look into it."
		f.mu.Unlock()
		f.poke()
		f.refresh()
	})
	f.buttons = append(f.buttons, button{spot, f.poke})
	return in.T + f.px(32+margin)
}

// tile shows one number and its last ten minutes.
func (f *flyout) tile(r rect, name, value string, top float64, color uint32, get func(watch.PointView) float64) {
	c := f.colors
	f.card(r, 16, c.card)
	in := rect{r.L + f.px(12), r.T + f.px(9), r.R - f.px(8), r.B}
	in.T += f.write(name, in, 13, c.soft, oneLine)
	f.write(value, in, 122, c.ink, oneLine)
	from, to := float64(r.L+f.px(12)), float64(r.R-f.px(12))
	low, high := float64(r.B-f.px(10)), float64(r.B-f.px(28))
	f.trace(f.state.Points, func(t int64) float64 {
		return to - float64(f.state.Now-t)/600000*(to-from)
	}, func(p watch.PointView) float64 { return low - math.Min(1, get(p)/top)*(low-high) }, low, color, from)
}

// diskRow says how to draw the disk: how busy it is if Windows says so, and
// otherwise how much is being read and written.
func diskRow(pts []watch.PointView, at watch.PointView) (top float64, value string, get func(watch.PointView) float64) {
	if at.Disk >= 0 {
		return 100, fmt.Sprintf("%.0f%%", at.Disk), func(p watch.PointView) float64 { return math.Max(0, p.Disk) }
	}
	top = 50e6
	for _, p := range pts {
		top = math.Max(top, p.IO)
	}
	return top, size(uint64(at.IO)) + "/s", func(p watch.PointView) float64 { return p.IO }
}

func (f *flyout) advice() string {
	st := f.state
	switch {
	case f.message != "":
		return f.message
	case !st.Settled:
		return "Checking what your apps are up to. This takes about 30 seconds."
	case len(st.Suggestions) == 0:
		return "Nothing is holding memory it doesn't need. Apps you leave open but don't touch show up after 30 minutes."
	case st.Roomy:
		return "You have plenty of free memory, so closing these won't make things faster."
	}
	return ""
}

func (f *flyout) back() {
	f.mu.Lock()
	f.ask, f.stuck, f.focus, f.mouse = nil, nil, -1, nowhere
	f.mu.Unlock()
	f.refresh()
}

// question shows what closing an app would do. Nothing has happened yet.
func (f *flyout) question(key string, force bool) {
	p, err := f.rec.Plan(key, force)
	f.mu.Lock()
	f.ask, f.stuck, f.forced, f.message, f.focus, f.mouse = nil, nil, force, "", -1, nowhere
	if err != nil {
		f.message = err.Error()
	} else {
		f.ask = &p
		pop := f.springFor("pop", 0)
		pop.at, pop.speed = -14, 0
		f.springFor("squash", 1).speed = -4
		f.animate()
	}
	f.mu.Unlock()
	f.refresh()
}

// close runs after a yes. Apps can take a while, so the window stays responsive.
func (f *flyout) close(p watch.Permit) {
	f.mu.Lock()
	f.ask, f.focus, f.mouse = nil, -1, nowhere
	f.busy = "Closing " + p.Name + "…"
	f.mu.Unlock()
	f.refresh()
	go func() {
		res, err := f.rec.Close(p.ID)
		freed := ""
		if res.Freed > 0 {
			freed = " That freed about " + size(res.Freed) + "."
		}
		msg := ""
		var stuck *watch.Permit
		switch {
		case err != nil:
			msg = err.Error()
		case res.Status == "closed":
			msg = p.Name + " closed." + freed
		case res.Status == "restarted":
			msg = p.Name + " stopped, but something started it again."
		case res.Status == "failed":
			msg = p.Name + " is still open. " + res.Error
		case p.Method == "ask":
			msg, stuck = p.Name+" is still open. It may be asking you to save something.", &p
		default:
			msg = "Part of " + p.Name + " is still running." + freed
		}
		f.mu.Lock()
		f.busy, f.message, f.stuck = "", msg, stuck
		f.happy = res.Status == "closed"
		visible := f.visible
		f.mu.Unlock()
		if visible {
			postMessage.Call(f.window, refreshMessage, 0, 0)
		} else {
			balloon("Gloop", msg) // the app's own "save?" window took over the screen
		}
	}()
}

func (f *flyout) paint() {
	var ps [96]byte
	dc, _, _ := beginPaint.Call(f.window, uintptr(unsafe.Pointer(&ps)))
	defer endPaint.Call(f.window, uintptr(unsafe.Pointer(&ps)))
	f.mu.Lock()
	defer f.mu.Unlock()
	var area rect
	getClientRect.Call(f.window, uintptr(unsafe.Pointer(&area)))
	w, h := uintptr(area.R), uintptr(area.B)
	mem, _, _ := createCompatDC.Call(dc)
	bmp, _, _ := createCompatBmp.Call(dc, w, h)
	old, _, _ := selectObject.Call(mem, bmp)
	if f.big {
		f.drawFull(mem, area)
	} else {
		f.draw(mem)
	}
	bitBlt.Call(dc, 0, 0, w, h, mem, 0, 0, 0xCC0020)
	selectObject.Call(mem, old)
	deleteObject.Call(bmp)
	deleteDC.Call(mem)
}

func (f *flyout) at(p [2]int32) int {
	for i, b := range f.buttons {
		if b.area.has(p[0], p[1]) {
			return i
		}
	}
	return -1
}

func (f *flyout) press(i int) {
	f.mu.Lock()
	var do func()
	if i >= 0 && i < len(f.buttons) {
		do = f.buttons[i].do
	}
	f.mu.Unlock()
	if do != nil {
		do()
	}
}

// handle deals with a window message, and says whether it did.
func (f *flyout) handle(msg, w, l uintptr) bool {
	if f.big {
		if done, ok := f.handleFull(msg, w, l); ok {
			return done
		}
	}
	switch msg {
	case 0x000F: // paint
		f.paint()
	case 0x0014: // erase, which would flicker
	case 0x0006: // focus changed
		if w&0xffff == 0 {
			f.hide()
		}
	case 0x0113, refreshMessage: // timer
		if msg == 0x0113 && w == animation {
			f.stepSprings()
			return true
		}
		f.mu.Lock()
		busy := f.ask != nil && !f.big
		f.mu.Unlock()
		if msg == refreshMessage {
			f.mu.Lock()
			if f.happy {
				f.happy = false
				f.jump()
			}
			f.mu.Unlock()
		}
		if !busy { // don't move buttons under someone answering a question
			f.refresh()
		}
	case 0x0200: // mouse moved
		f.mu.Lock()
		before := f.at(f.mouse)
		f.mouse = [2]int32{int32(int16(l)), int32(int16(l >> 16))}
		i := f.at(f.mouse)
		if i != before {
			f.feel()
		}
		f.mu.Unlock()
		if i != before {
			invalidate.Call(f.window, 0, 0)
			track := struct {
				Size, Flags uint32
				Window      uintptr
				Time        uint32
			}{24, 2, f.window, 0} // tell us when the pointer leaves
			trackMouse.Call(uintptr(unsafe.Pointer(&track)))
		}
		id := uintptr(32512)
		if i >= 0 {
			id = 32649
		}
		cur, _, _ := loadCursor.Call(0, id)
		setCursor.Call(cur)
	case 0x02A3: // pointer left
		f.mu.Lock()
		f.mouse, f.pressed = nowhere, -1
		f.feel()
		f.mu.Unlock()
		invalidate.Call(f.window, 0, 0)
	case 0x0201: // held down
		f.mu.Lock()
		f.mouse = [2]int32{int32(int16(l)), int32(int16(l >> 16))}
		f.pressed = f.at(f.mouse)
		f.feel()
		f.mu.Unlock()
	case 0x0202: // clicked
		f.mu.Lock()
		f.pressed = -1
		f.feel()
		f.mu.Unlock()
		f.mu.Lock()
		i := f.at([2]int32{int32(int16(l)), int32(int16(l >> 16))})
		f.mu.Unlock()
		f.press(i)
	case 0x0100: // key
		switch w {
		case 0x1B:
			f.mu.Lock()
			asking := f.ask != nil || f.stuck != nil
			f.mu.Unlock()
			if asking {
				f.back()
			} else {
				f.hide()
			}
		case 0x09:
			f.mu.Lock()
			if n := len(f.buttons); n > 0 {
				if f.ask == nil && f.stuck == nil {
					f.focus = (f.focus + 1) % n
				} else if f.focus--; f.focus < 0 {
					f.focus = n - 1 // in a question, start on the safe answer
				}
			}
			f.mu.Unlock()
			invalidate.Call(f.window, 0, 0)
		case 0x0D, 0x20:
			f.mu.Lock()
			i := f.focus
			f.mu.Unlock()
			f.press(i)
		}
	default:
		return false
	}
	return true
}

func size(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%.0f KB", float64(b)/1024)
}
