package main

import (
	"math"
	"time"
	"unsafe"
)

// Smooth shapes, springs, and the jelly that lives in the window.

var (
	plusFlush       = gdiplus.NewProc("GdipFlush")
	plusOffset      = gdiplus.NewProc("GdipSetPixelOffsetMode")
	plusBrush       = gdiplus.NewProc("GdipCreateSolidFill")
	plusDeleteBrush = gdiplus.NewProc("GdipDeleteBrush")
	plusNewPath     = gdiplus.NewProc("GdipCreatePath")
	plusDeletePath  = gdiplus.NewProc("GdipDeletePath")
	plusPathArc     = gdiplus.NewProc("GdipAddPathArc")
	plusPathCurve   = gdiplus.NewProc("GdipAddPathClosedCurve2")
	plusClosePath   = gdiplus.NewProc("GdipClosePathFigure")
	plusFillPath    = gdiplus.NewProc("GdipFillPath")
	plusDrawPath    = gdiplus.NewProc("GdipDrawPath")
	plusFillPolygon = gdiplus.NewProc("GdipFillPolygon")
	plusFillEllipse = gdiplus.NewProc("GdipFillEllipse")
	plusDrawArc     = gdiplus.NewProc("GdipDrawArc")
	plusClip        = gdiplus.NewProc("GdipSetClipPath")
	plusUnclip      = gdiplus.NewProc("GdipResetClip")
	plusCaps        = gdiplus.NewProc("GdipSetPenLineCap197819")
	systemParameter = user32.NewProc("SystemParametersInfoW")
)

type point [2]float32

// num passes a fraction to Windows, which takes them as raw bits.
func num(v float64) uintptr { return uintptr(math.Float32bits(float32(v))) }

func (f *flyout) startCanvas(dc uintptr) {
	f.dc, f.canvas = dc, 0
	setBkMode.Call(dc, 1)
	plusFromDC.Call(dc, uintptr(unsafe.Pointer(&f.canvas)))
	plusSmooth.Call(f.canvas, 4)
	plusOffset.Call(f.canvas, 4)
}

func (f *flyout) endCanvas() {
	plusDeleteCanvas.Call(f.canvas)
	f.canvas = 0
}

// Colors are 0xRRGGBB; see is how solid they are, from 0 to 1.
func withBrush(color uint32, see float64, do func(brush uintptr)) {
	var b uintptr
	plusBrush.Call(uintptr(uint32(see*255)<<24|color), uintptr(unsafe.Pointer(&b)))
	do(b)
	plusDeleteBrush.Call(b)
}

func withPen(color uint32, width float64, do func(pen uintptr)) {
	var p uintptr
	plusPen.Call(uintptr(0xff000000|color), num(width), 2, uintptr(unsafe.Pointer(&p)))
	plusJoin.Call(p, 2)
	plusCaps.Call(p, 2, 2, 0)
	do(p)
	plusDeletePen.Call(p)
}

// round makes a rectangle with round corners.
func round(x, y, w, h, r float64, do func(path uintptr)) {
	r = math.Min(r, math.Min(w, h)/2)
	var p uintptr
	plusNewPath.Call(0, uintptr(unsafe.Pointer(&p)))
	d := 2 * r
	for _, a := range [4][3]float64{{x, y, 180}, {x + w - d, y, 270}, {x + w - d, y + h - d, 0}, {x, y + h - d, 90}} {
		plusPathArc.Call(p, num(a[0]), num(a[1]), num(d), num(d), num(a[2]), num(90))
	}
	plusClosePath.Call(p)
	do(p)
	plusDeletePath.Call(p)
}

func (f *flyout) card(r rect, radius float64, color uint32) { f.cardGrown(r, radius, color, 0) }

// cardGrown draws a card a few pixels larger or smaller than its place.
func (f *flyout) cardGrown(r rect, radius float64, color uint32, by float64) {
	round(float64(r.L)-by, float64(r.T)-by*.6, float64(r.R-r.L)+2*by, float64(r.B-r.T)+1.2*by, radius*f.scale, func(p uintptr) {
		withBrush(color, 1, func(b uintptr) { plusFillPath.Call(f.canvas, b, p) })
	})
}

func (f *flyout) ring(r rect, radius float64, color uint32, width float64) {
	round(float64(r.L), float64(r.T), float64(r.R-r.L), float64(r.B-r.T), radius*f.scale, func(p uintptr) {
		withPen(color, width*f.scale, func(pen uintptr) { plusDrawPath.Call(f.canvas, pen, p) })
	})
}

// hill draws a line with its color fading into the space below it.
func (f *flyout) hill(pts []point, floor float64, color uint32) {
	if len(pts) < 2 {
		return
	}
	area := append(append([]point(nil), pts...), point{pts[len(pts)-1][0], float32(floor)}, point{pts[0][0], float32(floor)})
	withBrush(color, .22, func(b uintptr) {
		plusFillPolygon.Call(f.canvas, b, uintptr(unsafe.Pointer(&area[0])), uintptr(len(area)), 0)
	})
	withPen(color, 2.2*f.scale, func(p uintptr) {
		plusLines.Call(f.canvas, p, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
	})
}

// A spring heads for its target, overshoots a little, and settles.
// near is how close counts as there: tiny for shapes, a fraction of a pixel for
// distances.
type spring struct{ at, speed, target, near float64 }

func (s *spring) step(dt float64) (moving bool) {
	s.speed += ((s.target-s.at)*340 - s.speed*15) * dt
	s.at += s.speed * dt
	near := math.Max(s.near, .004)
	if math.Abs(s.target-s.at) < near && math.Abs(s.speed) < near*10 {
		s.at, s.speed = s.target, 0
		return false
	}
	return true
}

// springFor finds a spring by name, or makes one already at rest.
func (f *flyout) springFor(name string, rest float64) *spring {
	s := f.springs[name]
	if s == nil {
		s = &spring{at: rest, target: rest}
		f.springs[name] = s
	}
	return s
}

// lively says whether to animate at all. Not when Windows is set to have no
// animations, and not while the PC is struggling: that would only make it worse.
func (f *flyout) lively() bool {
	on := uint32(1)
	systemParameter.Call(0x1042, 0, uintptr(unsafe.Pointer(&on)), 0)
	// The latest reading, not the moment being looked back at.
	if n := len(f.state.Points); n > 0 && f.state.Points[n-1].CPU >= 80 {
		return false
	}
	if n := len(f.state.Moments); n > 0 && f.state.Moments[n-1].Ongoing {
		return false
	}
	return on != 0
}

const animation = 2 // timer number

// animate starts the clock if any spring has somewhere to go.
func (f *flyout) animate() {
	if !f.visible {
		return
	}
	if !f.lively() {
		for _, s := range f.springs {
			s.at, s.speed = s.target, 0
		}
		return
	}
	if !f.moving {
		f.moving, f.stepped = true, time.Now()
		setTimer.Call(f.window, animation, 15, 0)
	}
}

func (f *flyout) stepSprings() {
	f.mu.Lock()
	now := time.Now()
	dt := math.Min(now.Sub(f.stepped).Seconds(), .05)
	f.stepped = now
	still := true
	slide := f.springs["slide"]
	sliding := slide != nil && (slide.at != slide.target || slide.speed != 0)
	for _, s := range f.springs {
		// Small steps keep a stiff spring from flying off on a slow PC.
		for left := dt; left > 0; left -= .008 {
			if s.step(math.Min(left, .008)) {
				still = false
			}
		}
	}
	if still {
		f.moving = false
		killTimer.Call(f.window, animation)
	}
	f.mu.Unlock()
	if sliding && !f.big {
		f.place()
	}
	invalidate.Call(f.window, 0, 0)
}

// poke squashes the jelly.
func (f *flyout) poke() {
	f.mu.Lock()
	f.springFor("squash", 1).speed = -7
	f.animate()
	f.mu.Unlock()
}

// jump is for good news.
func (f *flyout) jump() {
	f.springFor("squash", 1).speed = 5
	f.springFor("hop", 0).speed = -9
	f.animate()
}

type mood int

const (
	happy mood = iota
	unsure
	worried
)

// jelly draws the character standing on (x, floor). It fills up with memory.
func (f *flyout) jelly(x, floor, size float64, m mood) {
	c := f.colors
	squash, hop := f.springFor("squash", 1), f.springFor("hop", 0)
	level := f.springFor("level", f.now.Mem/100)
	tall := math.Max(.6, math.Min(1.4, squash.at))
	w, h := size*(2-tall), size*.92*tall
	floor += hop.at * size * .5
	left, top := x-w/2, floor-h
	at := func(px, py float64) point { return point{float32(left + px*w), float32(top + py*h)} }

	liquid := c.mem
	if m == worried {
		liquid = 0xff5468
	}
	shape := []point{at(.5, .02), at(.83, .14), at(.98, .52), at(.93, .9), at(.72, .985), at(.5, .97),
		at(.28, .985), at(.07, .9), at(.02, .52), at(.17, .14)}
	var body uintptr
	plusNewPath.Call(0, uintptr(unsafe.Pointer(&body)))
	plusPathCurve.Call(body, uintptr(unsafe.Pointer(&shape[0])), uintptr(len(shape)), num(.55))
	withBrush(c.jelly, 1, func(b uintptr) { plusFillPath.Call(f.canvas, b, body) })

	// The liquid leans while it wobbles.
	plusClip.Call(f.canvas, body, 1)
	surface := 1 - math.Max(.06, math.Min(1.05, level.at))*.94
	lean := math.Max(-.12, math.Min(.12, squash.speed*.025))
	wave := []point{at(-.1, 1.1)}
	for i := 0; i <= 12; i++ {
		t := float64(i) / 12
		wave = append(wave, at(t*1.2-.1, surface+lean*(t-.5)*2+.018*math.Sin(t*9)))
	}
	wave = append(wave, at(1.1, 1.1))
	withBrush(liquid, 1, func(b uintptr) {
		plusFillPolygon.Call(f.canvas, b, uintptr(unsafe.Pointer(&wave[0])), uintptr(len(wave)), 0)
	})
	plusUnclip.Call(f.canvas)
	withPen(c.outline, size*.045, func(p uintptr) { plusDrawPath.Call(f.canvas, p, body) })
	plusDeletePath.Call(body)

	dot := func(px, py, r float64, color uint32, see float64) {
		p := at(px, py)
		withBrush(color, see, func(b uintptr) {
			plusFillEllipse.Call(f.canvas, b, num(float64(p[0])-r*size), num(float64(p[1])-r*size), num(2*r*size), num(2*r*size))
		})
	}
	dot(.3, .2, .055, 0xffffff, .75) // a shine
	for _, px := range []float64{.34, .66} {
		dot(px, .5, .066, c.outline, 1)
		dot(px+.02, .475, .022, 0xffffff, 1)
	}
	mouth := func(px, py, w, h, from, sweep float64) {
		p := at(px-w/2, py)
		withPen(c.outline, size*.04, func(pen uintptr) {
			plusDrawArc.Call(f.canvas, pen, num(float64(p[0])), num(float64(p[1])), num(w*size), num(h*size), num(from), num(sweep))
		})
	}
	switch m {
	case happy:
		mouth(.5, .53, .2, .16, 20, 140)
	case unsure:
		mouth(.5, .6, .1, .1, 0, 360)
	case worried:
		mouth(.5, .66, .2, .14, 200, 140)
		dot(.87, .24, .05, c.disk, 1) // a drop of sweat
		dot(.87, .19, .028, c.disk, 1)
	}
}
