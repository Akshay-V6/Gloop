package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/Akshay-V6/gloop/internal/watch"
)

// The full window: the last hour, which you can click to go back to, and
// everything that was running then. It shares its drawing with the panel.

var (
	bringForward = user32.NewProc("BringWindowToTop")
	isMinimized  = user32.NewProc("IsIconic")
)

type view struct {
	minutes int       // how much to show
	pinned  time.Time // the moment being looked at; zero means now
	sortBy  int       // 0 memory, 1 processor, 2 disk
	scroll  int
	marked  time.Time // the moment the marker was last sent to
	placed  bool      // given its first size
	rows    int       // how many rows fit
	plot    rect      // where the chart was last drawn
}

func (f *flyout) showFull() {
	st := f.rec.State(time.Now())
	f.mu.Lock()
	first := !f.visible
	f.setColors()
	f.visible = true
	if first {
		f.minutes = 60
		if st.Now-st.Started < 10*60000 {
			f.minutes = 10 // an hour would be mostly empty
		}
		f.pinned, f.scroll, f.message, f.focus, f.mouse = time.Time{}, 0, "", -1, nowhere
		if f.busy == "" {
			f.ask, f.stuck = nil, nil
		}
	}
	dark := uint32(0)
	if f.colors == nightColors {
		dark = 1
	}
	f.mu.Unlock()
	dwmSetAttribute.Call(f.window, 20, uintptr(unsafe.Pointer(&dark)), 4)
	f.setScale()
	if first {
		f.mu.Lock()
		f.springs = map[string]*spring{"squash": {at: .7, target: 1}, "pop": {near: .3}, "level": {target: float64(st.TotalMem-st.FreeMem) / math.Max(1, float64(st.TotalMem))}}
		f.mu.Unlock()
	}
	how := uintptr(5)
	if m, _, _ := isMinimized.Call(f.window); m != 0 {
		how = 9 // restore
	} else if first {
		var screen rect
		systemParameter.Call(0x30, 0, uintptr(unsafe.Pointer(&screen)), 0) // what the taskbar leaves free
		if !f.placed && screen.R > 0 {
			f.placed = true
			w := min(f.px(1040), screen.R-screen.L)
			h := min(f.px(880), screen.B-screen.T)
			setWindowPos.Call(f.window, 0, uintptr(screen.L+(screen.R-screen.L-w)/2), uintptr(screen.T+(screen.B-screen.T-h)/2),
				uintptr(w), uintptr(h), 0x0014)
		}
	}
	f.refresh()
	showWindow.Call(f.window, how)
	bringForward.Call(f.window)
	setForeground.Call(f.window)
	setTimer.Call(f.window, 1, 2000, 0)
	f.mu.Lock()
	f.animate()
	f.mu.Unlock()
}

// handleFull deals with what the full window does differently. The second
// result says whether it did.
func (f *flyout) handleFull(msg, w, l uintptr) (bool, bool) {
	switch msg {
	case 0x0010: // the X only hides it; the gauge keeps recording
		f.hide()
	case 0x0006: // unlike the panel, it stays when you click elsewhere
		return false, true
	case 0x0005: // resized
		invalidate.Call(f.window, 0, 0)
	case 0x0024: // smallest useful size
		f.mu.Lock()
		s := math.Max(1, f.scale)
		f.mu.Unlock()
		limits := (*[10]int32)(ptr(l))
		limits[6], limits[7] = int32(800*s), int32(600*s)
	case 0x02E0: // moved to a screen with a different text size
		f.setScale()
		r := (*rect)(ptr(l))
		setWindowPos.Call(f.window, 0, uintptr(r.L), uintptr(r.T), uintptr(r.R-r.L), uintptr(r.B-r.T), 0x0014)
	case 0x020A: // wheel
		f.mu.Lock()
		f.scroll -= int(int16(w>>16)) / 40
		f.mu.Unlock()
		invalidate.Call(f.window, 0, 0)
	case 0x0200:
		f.mu.Lock()
		was := f.plot.has(f.mouse[0], f.mouse[1])
		now := f.plot.has(int32(int16(l)), int32(int16(l>>16)))
		f.mu.Unlock()
		if was || now {
			invalidate.Call(f.window, 0, 0)
		}
		return false, false // the shared code still has to note the position
	case 0x0202:
		x, y := int32(int16(l)), int32(int16(l>>16))
		f.mu.Lock()
		hit := f.plot.has(x, y) && !f.asking()
		t := f.timeAt(x)
		f.mu.Unlock()
		if !hit {
			return false, false
		}
		f.pin(t)
	case 0x0100:
		f.mu.Lock()
		asking, at := f.asking(), f.pinned
		step := 30 * time.Second
		if f.minutes == 10 {
			step = 5 * time.Second
		}
		now := time.UnixMilli(f.state.Now)
		f.mu.Unlock()
		if asking {
			return false, false
		}
		if at.IsZero() {
			at = now
		}
		switch w {
		case 0x25:
			f.pin(at.Add(-step))
		case 0x27:
			if at = at.Add(step); !at.Before(now) {
				at = time.Time{}
			}
			f.pin(at)
		case 0x1B:
			f.pin(time.Time{})
		default:
			return false, false
		}
	default:
		return false, false
	}
	return true, true
}

// ptr turns a message's number back into the address it is.
func ptr(l uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&l)) }

func (f *flyout) pin(t time.Time) {
	f.mu.Lock()
	if len(f.state.Points) > 0 && !t.IsZero() {
		if first := time.UnixMilli(f.state.Points[0].T); t.Before(first) {
			t = first
		}
	}
	f.pinned, f.message = t, ""
	f.springFor("squash", 1).speed = -3
	f.animate()
	f.mu.Unlock()
	f.refresh()
}

func (f *flyout) timeAt(x int32) time.Time {
	part := float64(f.plot.R-x) / math.Max(1, float64(f.plot.R-f.plot.L))
	return time.UnixMilli(f.state.Now - int64(part*float64(f.minutes)*60000))
}

func clock(ms int64) string { return time.UnixMilli(ms).Format("3:04 PM") }

func (f *flyout) drawFull(dc uintptr, area rect) {
	f.startCanvas(dc)
	defer f.endCanvas()
	f.buttons = f.buttons[:0]
	c := f.colors
	focus, mouse := f.focus, f.mouse
	if f.asking() {
		f.focus, f.mouse = -1, nowhere // these belong to the question, drawn last
	}
	f.block(area, c.paper)
	m := f.px(28)
	in := rect{m, f.px(22), area.R - m, area.B - f.px(20)}

	// What was going on
	x := f.button("It's slow now", in.R, in.T, solid, func() {
		at := f.rec.Mark()
		if !at.IsZero() {
			f.refresh()
			f.pin(at)
		}
	})
	if !f.pinned.IsZero() {
		x = f.button("Back to now", x-f.px(8), in.T, plain, func() { f.pin(time.Time{}) })
	}
	tall := 104 * f.scale
	spot := rect{in.L, in.T, in.L + int32(tall), in.T + int32(tall)}
	if !f.asking() {
		f.jelly(float64(in.L)+tall/2, float64(in.T)+tall, tall, f.mood())
	}
	head := rect{in.L + int32(tall) + f.px(22), in.T + f.px(4), x - f.px(20), in.B}
	when := "Right now"
	if !f.pinned.IsZero() {
		when = "At " + time.UnixMilli(f.now.At).Format("3:04:05 PM")
	}
	head.T += f.write(when, head, 15, c.soft, oneLine)
	title, detail := "All good. Nothing is slowing you down.", "When it feels slow, come back and click that moment on the chart."
	if !f.pinned.IsZero() {
		title = "Nothing stood out here."
		detail = "Memory, processor and disk had room. It could be the internet, graphics card or heat, which aren't measured."
	}
	who := ""
	for i, cause := range f.now.Causes {
		if i > 0 {
			detail += " Also: " + strings.ToLower(cause.Title[:1]) + cause.Title[1:] + "."
			continue
		}
		title, detail = cause.Title, cause.Detail
		var names []string
		for _, a := range cause.Apps {
			names = append(names, a.Name+" "+a.Amount)
		}
		who = strings.Join(names, ",  ")
	}
	head.T += f.write(title, head, 128, c.ink, oneLine) + f.px(2)
	head.R = in.R
	head.T += f.write(detail, head, 15, c.soft, wrap)
	head.T += f.write(who, head, 115, c.ink, oneLine)
	in.T = max(head.T, spot.B) + f.px(12)

	in.T = f.drawHistory(in)
	in.T += f.px(18)

	left, right := in, in
	left.R = in.L + (in.R-in.L)*2/5 - f.px(14)
	right.L = in.L + (in.R-in.L)*2/5 + f.px(14)
	f.drawSuggestions(left)
	f.drawApps(right)
	f.buttons = append(f.buttons, button{spot, f.poke})

	if f.asking() {
		// Everything behind the question stops working until it's answered.
		withBrush(c.paper, .72, func(b uintptr) {
			all := []point{{0, 0}, {float32(area.R), 0}, {float32(area.R), float32(area.B)}, {0, float32(area.B)}}
			plusFillPolygon.Call(f.canvas, b, uintptr(unsafe.Pointer(&all[0])), 4, 0)
		})
		w := f.px(500)
		box := rect{(area.R - w) / 2, f.px(170), (area.R + w) / 2, 4000}
		inner := rect{box.L + f.px(26), box.T + f.px(26), box.R - f.px(26), 4000}
		box.B = f.questionHeight(inner) + f.px(8)
		f.buttons = f.buttons[:0]
		pop := f.springFor("pop", 0)
		f.cardGrown(box, 26, c.card, pop.at*f.scale)
		f.focus, f.mouse = focus, mouse
		f.drawAsking(inner)
	}
}

// questionHeight lays the question out somewhere it can't be seen.
func (f *flyout) questionHeight(in rect) int32 {
	const away = 20000
	in.L, in.R = in.L+away, in.R+away
	return f.drawAsking(in)
}

func (f *flyout) drawHistory(in rect) int32 {
	c, st := f.colors, f.state
	hint := "Click the chart to go back to that moment."
	rowH := f.px(62)
	top := in.T + f.px(40)
	f.plot = rect{in.L + f.px(6), top + f.px(4), in.R - f.px(6), top + f.px(4) + rowH*3}
	hovering := f.plot.has(f.mouse[0], f.mouse[1]) && !f.asking()
	cursor := f.pinned
	if hovering {
		cursor = f.timeAt(f.mouse[0])
		hint = cursor.Format("3:04:05 PM")
	}
	x := in.R
	for _, r := range []struct {
		n    int
		name string
	}{{60, "1 hour"}, {10, "10 minutes"}} {
		n, kind := r.n, quiet
		if f.minutes == n {
			kind = plain // only the one in use is filled in
		}
		x = f.button(r.name, x, in.T, kind, func() {
			f.mu.Lock()
			f.minutes = n
			if !f.pinned.IsZero() && f.state.Now-f.pinned.UnixMilli() > int64(n)*60000 {
				f.pinned = time.Time{}
			}
			f.mu.Unlock()
			f.refresh()
		}) - f.px(6)
	}
	f.write(hint, rect{in.L + f.px(4), in.T, x, in.T + f.px(32)}, 14, c.soft, middle)

	f.card(rect{in.L, top, in.R, f.plot.B + f.px(28)}, 20, c.card)
	length := int64(f.minutes) * 60000
	start := st.Now - length
	wide := float64(f.plot.R - f.plot.L)
	at := func(t int64) float64 { return float64(f.plot.L) + float64(t-start)/float64(length)*wide }
	for _, m := range st.Moments {
		if m.End > start {
			l := int32(math.Max(float64(f.plot.L), at(m.Start)))
			f.card(rect{l, f.plot.T + f.px(4), max(l+f.px(6), int32(at(m.End))), f.plot.B}, 9, c.band)
		}
	}
	step := int64(10 * 60000)
	if f.minutes == 10 {
		step = 2 * 60000
	}
	for t := (start/step + 1) * step; t < st.Now; t += step {
		px := int32(at(t))
		if px > f.plot.L+f.px(36) && px < f.plot.R-f.px(36) {
			f.write(clock(t), rect{px - f.px(50), f.plot.B + f.px(4), px + f.px(50), f.plot.B + f.px(24)}, 13, c.soft, centered)
		}
	}
	var pts []watch.PointView
	for _, p := range st.Points {
		if p.T >= start {
			pts = append(pts, p)
		}
	}
	// The numbers on the right belong to the cursor, or to the latest reading.
	var near watch.PointView
	if len(pts) > 0 {
		near = pts[len(pts)-1]
		if !cursor.IsZero() {
			i := sort.Search(len(pts), func(i int) bool { return pts[i].T >= cursor.UnixMilli() })
			near = pts[min(i, len(pts)-1)]
		}
	}
	diskTop, diskNow, disk := diskRow(pts, near)
	for i, r := range []struct {
		name, value string
		top         float64
		color       uint32
		get         func(watch.PointView) float64
	}{
		{"Memory", fmt.Sprintf("%.0f%%", near.Mem), 100, c.mem, func(p watch.PointView) float64 { return p.Mem }},
		{"Processor", fmt.Sprintf("%.0f%%", near.CPU), 100, c.cpu, func(p watch.PointView) float64 { return p.CPU }},
		{"Disk", diskNow, diskTop, c.disk, disk},
	} {
		base := f.plot.T + rowH*int32(i+1)
		low, high := float64(base-f.px(4)), float64(base-rowH+f.px(22))
		f.trace(pts, at, func(p watch.PointView) float64 { return low - math.Min(1, r.get(p)/r.top)*(low-high) }, low, r.color, float64(f.plot.L))
		label := rect{f.plot.L + f.px(8), base - rowH + f.px(2), f.plot.R - f.px(8), base}
		f.write(r.name, label, 114, c.ink, oneLine)
		f.write(r.value, label, 14, c.ink, oneLine|alignRight)
	}
	marker := func(px, wide float64) {
		t, b := float64(f.plot.T), float64(f.plot.B)
		round(px-wide/2, t, wide, b-t, wide/2, func(p uintptr) {
			withBrush(c.ink, 1, func(br uintptr) { plusFillPath.Call(f.canvas, br, p) })
		})
		if wide > 2*f.scale {
			d := 13 * f.scale
			withBrush(c.accent, 1, func(br uintptr) { plusFillEllipse.Call(f.canvas, br, num(px-d/2), num(t-d/2), num(d), num(d)) })
		}
	}
	if !f.pinned.IsZero() {
		// It springs over to where you click, then drifts along with the chart.
		want := at(f.pinned.UnixMilli())
		s := f.springFor("marker", want)
		s.near = .3
		if f.marked.Equal(f.pinned) || f.marked.IsZero() {
			s.at += want - s.target
			s.target = want
		} else {
			s.target = want
			f.animate()
			if !f.moving {
				s.at = want
			}
		}
		f.marked = f.pinned
		marker(s.at, 3*f.scale)
	}
	if hovering {
		marker(float64(f.mouse[0]), f.scale)
	}

	// Slow moments, newest first
	y := f.plot.B + f.px(40)
	if len(st.Moments) == 0 {
		f.write("No slow moments so far.", rect{in.L + f.px(4), y, in.R, y + f.px(32)}, 14, c.soft, middle)
		return y + f.px(32)
	}
	name := "Slow moments"
	f.write(name, rect{in.L + f.px(4), y, in.R, y + f.px(32)}, 14, c.soft, middle)
	x = in.L + f.width(name, 14) + f.px(16)
	for i := len(st.Moments) - 1; i >= 0; i-- {
		mo := st.Moments[i]
		secs := (mo.End - mo.Start) / 1000
		label := clock(mo.Start) + ", "
		switch {
		case mo.Marked:
			label += "you noticed"
		case mo.Ongoing:
			label += "still going"
		case secs < 90:
			label += fmt.Sprintf("%d seconds", max(secs, 2))
		default:
			label += fmt.Sprintf("%d minutes", (secs+30)/60)
		}
		w := f.width(label, 114) + f.px(28)
		if x+w > in.R {
			break
		}
		mid := time.UnixMilli((mo.Start + mo.End) / 2)
		f.button(label, x+w, y, plain, func() {
			f.mu.Lock()
			if f.state.Now-mid.UnixMilli() > int64(f.minutes)*60000 {
				f.minutes = 60
			}
			f.mu.Unlock()
			f.pin(mid)
		})
		x += w + f.px(8)
	}
	return y + f.px(32)
}

// trace draws one line. A screen can't show more than one point per pixel, so
// it keeps the highest in each, and short spikes survive.
func (f *flyout) trace(pts []watch.PointView, x func(int64) float64, y func(watch.PointView) float64,
	floor float64, color uint32, from float64) {
	var out []point
	flush := func() {
		f.hill(out, floor, color)
		out = nil
	}
	for _, p := range pts {
		if p.Gap {
			flush()
		}
		if x(p.T) < from {
			continue
		}
		q := point{float32(x(p.T)), float32(y(p))}
		if n := len(out); n > 0 && int(out[n-1][0]) == int(q[0]) {
			out[n-1][1] = min(out[n-1][1], q[1])
			continue
		}
		out = append(out, q)
	}
	flush()
}

func (f *flyout) drawSuggestions(in rect) {
	c := f.colors
	in.T += f.write("Worth closing", in, 119, c.ink, oneLine) + f.px(3)
	in.T += f.write(f.advice(), in, 14, c.soft, wrap)
	for i, s := range f.state.Suggestions {
		in.T += f.px(8)
		if in.T+f.px(76) > in.B {
			f.write(fmt.Sprintf("And %d more. Make the window taller to see them.", len(f.state.Suggestions)-i), in, 13, c.soft, wrap)
			return
		}
		in.T += f.suggestion(s, in)
	}
}

// suggestion draws one, and returns its height.
func (f *flyout) suggestion(s watch.Suggestion, in rect) int32 {
	c, pad := f.colors, f.px(12)
	size := size(s.Mem)
	button := f.width("Close", 114) + f.px(28)
	words := rect{in.L + pad, in.T + f.px(9), in.R - pad - button - f.px(12), in.B}
	tall := f.px(22) + f.measure(s.Reason, words, 13) + f.px(18)
	tall = max(tall, f.px(56))
	f.card(rect{in.L, in.T, in.R, in.T + tall}, 16, c.card)
	f.button("Close", in.R-pad, in.T+(tall-f.px(32))/2, plain, func() { f.question(s.Key, false) })
	f.write(size, words, 115, c.ink, oneLine|alignRight)
	name := words
	name.R -= f.width(size, 115) + f.px(8)
	words.T += f.write(s.Name, name, 115, c.ink, oneLine) + f.px(1)
	f.write(s.Reason, words, 13, c.soft, wrap)
	return tall
}

func (f *flyout) drawApps(in rect) {
	c := f.colors
	title := "What's running"
	if !f.pinned.IsZero() {
		title = "What was running at " + clock(f.now.At)
	}
	in.T += f.write(title, in, 119, c.ink, oneLine) + f.px(8)
	f.card(rect{in.L, in.T, in.R, in.B}, 20, c.card)
	in.L, in.R, in.T, in.B = in.L+f.px(16), in.R-f.px(16), in.T+f.px(8), in.B-f.px(6)

	apps := append([]watch.AppView(nil), f.now.Apps...)
	by := func(a watch.AppView) float64 { return []float64{float64(a.Mem), a.CPU, a.IO}[f.sortBy] }
	sort.SliceStable(apps, func(i, j int) bool { return by(apps[i]) > by(apps[j]) })

	edges := [3]int32{in.R - f.px(246), in.R - f.px(166), in.R - f.px(80)}
	for i, name := range []string{"Memory", "Processor", "Disk"} {
		size, color := 14, c.soft
		if f.sortBy == i {
			size, color = 114, c.ink
		}
		r := rect{edges[i] - f.px(76), in.T, edges[i], in.T + f.px(24)}
		f.write(name, r, size, color, middle|alignRight)
		f.buttons = append(f.buttons, button{r, func() {
			f.mu.Lock()
			f.sortBy, f.scroll = i, 0
			f.mu.Unlock()
			invalidate.Call(f.window, 0, 0)
		}})
	}
	in.T += f.px(26)
	rowH := f.px(40)
	f.rows = int(max(1, (in.B-in.T)/rowH))
	f.scroll = max(0, min(f.scroll, len(apps)-f.rows))
	for _, a := range apps[f.scroll:min(len(apps), f.scroll+f.rows)] {
		f.block(rect{in.L, in.T, in.R, in.T + 1}, c.line)
		row := rect{in.L, in.T, in.R, in.T + rowH}
		note, color := "", c.soft
		switch {
		case a.Hung:
			note, color = "Not responding", c.alarm
		case !a.Running:
			note = "Closed since then"
		case a.Protected != "":
			note = a.Protected
		case a.Kept:
			note = "Never suggested"
		}
		name := rect{in.L, in.T, edges[0] - f.px(64), row.B}
		if note == "" {
			f.write(a.Name, name, 15, c.ink, middle|0x8000)
		} else {
			name.T += f.px(3)
			f.write(a.Name, name, 15, c.ink, oneLine)
			name.T += f.px(18)
			f.write(note, name, 12, color, oneLine)
		}
		disk := "0"
		if a.IO >= 1024 {
			disk = size(uint64(a.IO)) + "/s"
		}
		cpu := fmt.Sprintf("%.0f%%", a.CPU)
		if a.CPU > 0 && a.CPU < 1 {
			cpu = "<1%"
		}
		for i, v := range []string{size(a.Mem), cpu, disk} {
			f.write(v, rect{edges[i] - f.px(80), row.T, edges[i], row.B}, 14, c.ink, middle|alignRight)
		}
		if a.Running && a.Protected == "" {
			f.button("Close", in.R, in.T+f.px(4), plain, func() { f.question(a.Key, false) })
		}
		in.T += rowH
	}
	// A thin bar shows there is more to scroll to.
	if len(apps) > f.rows {
		h := rowH * int32(f.rows)
		top := in.T - h
		bar := max(f.px(20), h*int32(f.rows)/int32(len(apps)))
		y := top + (h-bar)*int32(f.scroll)/int32(len(apps)-f.rows)
		f.card(rect{in.R + f.px(6), y, in.R + f.px(11), y + bar}, 3, c.line)
	}
}
