package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/Akshay-V6/gloop/internal/watch"
)

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")

	registerClass   = user32.NewProc("RegisterClassExW")
	createWindow    = user32.NewProc("CreateWindowExW")
	defWindowProc   = user32.NewProc("DefWindowProcW")
	getMessage      = user32.NewProc("GetMessageW")
	dispatch        = user32.NewProc("DispatchMessageW")
	createIcon      = user32.NewProc("CreateIconFromResourceEx")
	createMenu      = user32.NewProc("CreatePopupMenu")
	appendMenu      = user32.NewProc("AppendMenuW")
	trackMenu       = user32.NewProc("TrackPopupMenu")
	destroyMenu     = user32.NewProc("DestroyMenu")
	getCursorPos    = user32.NewProc("GetCursorPos")
	setForeground   = user32.NewProc("SetForegroundWindow")
	taskbarMessage  = user32.NewProc("RegisterWindowMessageW")
	findWindow      = user32.NewProc("FindWindowW")
	allowForeground = user32.NewProc("AllowSetForegroundWindow")
	sendTimeout     = user32.NewProc("SendMessageTimeoutW")
	destroyIcon     = user32.NewProc("DestroyIcon")
	messageBox      = user32.NewProc("MessageBoxW")
	notifyIcon      = shell32.NewProc("Shell_NotifyIconW")
)

// build goes up with each release.
const build = 5

const (
	trayMessage    = 0x8001
	leftUp         = 0x0202
	rightUp        = 0x0205
	balloonClicked = 0x0405
	refreshMessage = 0x8002
	showMessage    = 0x8003
	buildMessage   = 0x8005
	stepAside      = 0x8006
	statusMessage  = 0x8004
)

type notifyData struct {
	Size        uint32
	Window      uintptr
	ID, Flags   uint32
	Message     uint32
	Icon        uintptr
	Tip         [128]uint16
	State, Mask uint32
	Info        [256]uint16
	Version     uint32
	InfoTitle   [64]uint16
	InfoFlags   uint32
	GUID        [16]byte
	BalloonIcon uintptr
}

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

var trayIcon notifyData

func text(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

// showRunning brings up the copy that is already running, if there is one.
func showRunning(demo bool) bool {
	class := className(demo)
	w, _, _ := findWindow.Call(uintptr(unsafe.Pointer(text(class))), 0)
	if w == 0 && !demo {
		class = oldName + "Jelly"
		w, _, _ = findWindow.Call(uintptr(unsafe.Pointer(text(class))), 0)
	}
	if w == 0 {
		return false
	}
	allowForeground.Call(^uintptr(0))
	var theirs uintptr
	sendTimeout.Call(w, buildMessage, 0, 0, 2, 1000, uintptr(unsafe.Pointer(&theirs)))
	if theirs >= build {
		postMessage.Call(w, showMessage, 0, 0)
		return true
	}
	// An older copy steps aside for a newer one. Give it time to tidy up.
	postMessage.Call(w, stepAside, build, 0)
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if w, _, _ := findWindow.Call(uintptr(unsafe.Pointer(text(class))), 0); w == 0 {
			return false
		}
	}
	return true
}

func className(demo bool) string {
	if demo {
		return "GloopDemo"
	}
	return "Gloop"
}

func tray(rec *watch.Recorder, save func([]string), demo, hidden bool) error {
	runtime.LockOSThread() // Windows sends a window's messages to the thread that made it
	if setDpiAwareness.Find() == nil {
		setDpiAwareness.Call(^uintptr(3)) // draw sharply on every screen
	}
	startup := struct {
		Version uint32
		_       [5]uint32
	}{Version: 1}
	var plus uintptr
	plusStartup.Call(uintptr(unsafe.Pointer(&plus)), uintptr(unsafe.Pointer(&startup)), 0)

	full := &flyout{rec: rec, save: save, focus: -1, mouse: nowhere, pressed: -1, springs: map[string]*spring{}, big: true, view: view{minutes: 60}}
	f := &flyout{rec: rec, save: save, focus: -1, mouse: nowhere, pressed: -1, springs: map[string]*spring{}, full: full.showFull}
	quit := func() { removeTray(); os.Exit(0) }
	restarted, _, _ := taskbarMessage.Call(uintptr(unsafe.Pointer(text("TaskbarCreated"))))
	handler := syscall.NewCallback(func(window, msg, w, l uintptr) uintptr {
		if window == full.window && window != 0 {
			if full.handle(msg, w, l) {
				return 0
			}
			r, _, _ := defWindowProc.Call(window, msg, w, l)
			return r
		}
		switch {
		case msg == trayMessage && l == leftUp:
			f.toggle()
		case msg == buildMessage:
			return build
		case msg == stepAside:
			if w > build {
				quit()
			}
		case msg == trayMessage && l == balloonClicked, msg == showMessage:
			f.show()
		case msg == trayMessage && l == rightUp:
			menu(window, f, quit)
		case msg == trayMessage:
		case msg == statusMessage:
			status(rec)
		case msg == restarted && restarted != 0:
			notifyIcon.Call(0, uintptr(unsafe.Pointer(&trayIcon))) // Explorer restarted and forgot us
		case f.window != 0 && f.handle(msg, w, l):
		default:
			r, _, _ := defWindowProc.Call(window, msg, w, l)
			return r
		}
		return 0
	})
	class := windowClass{Proc: handler, Name: text(className(demo)), Style: 0x20000} // with a shadow
	class.Size = uint32(unsafe.Sizeof(class))
	registerClass.Call(uintptr(unsafe.Pointer(&class)))
	// A tool window has no button of its own on the taskbar.
	window, _, _ := createWindow.Call(0x88, uintptr(unsafe.Pointer(class.Name)), uintptr(unsafe.Pointer(text("Gloop"))),
		0x80000000, 0, 0, 1, 1, 0, 0, 0, 0)
	if window == 0 {
		return errors.New("Windows wouldn't open the panel")
	}
	f.window = window
	plainClass := class
	plainClass.Name, plainClass.Style = text(className(demo)+"Full"), 0
	registerClass.Call(uintptr(unsafe.Pointer(&plainClass)))
	useDefault := uintptr(0x80000000)
	full.window, _, _ = createWindow.Call(0, uintptr(unsafe.Pointer(plainClass.Name)), uintptr(unsafe.Pointer(text("Gloop - the last hour"))),
		0xCF0000, useDefault, useDefault, 1000, 780, 0, 0, 0, 0)
	round := uint32(2)
	dwmSetAttribute.Call(window, 33, uintptr(unsafe.Pointer(&round)), 4)

	fullWindow = full.window
	trayIcon = notifyData{Window: window, ID: 1, Flags: 7, Message: trayMessage}
	trayIcon.Size = uint32(unsafe.Sizeof(trayIcon))
	status(rec)
	notifyIcon.Call(0, uintptr(unsafe.Pointer(&trayIcon)))
	go func() {
		for range time.Tick(4 * time.Second) {
			postMessage.Call(window, statusMessage, 0, 0)
		}
	}()
	if !hidden {
		f.show()
	}
	var msg [64]byte
	for {
		if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			return nil
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

var (
	drawnLevel = -1
	drawnSlow  bool
	fullWindow uintptr
	toldAt     time.Time
	toldMoment int64
)

// status keeps the icon, its tooltip and the notification up to date.
func status(rec *watch.Recorder) {
	d, ok := rec.Explain(time.Now())
	st := rec.State(time.Now())
	slow := len(st.Moments) > 0 && st.Moments[len(st.Moments)-1].Ongoing
	level := int(d.Mem / 4) // only redraw when it would look different
	if !ok {
		level = 0
	}
	if level != drawnLevel || slow != drawnSlow {
		drawnLevel, drawnSlow = level, slow
		img := drawIcon(d.Mem/100, slow)
		old := trayIcon.Icon
		trayIcon.Icon, _, _ = createIcon.Call(uintptr(unsafe.Pointer(&img[0])), uintptr(len(img)), 1, 0x30000, 32, 32, 0)
		defer destroyIcon.Call(old)
		if fullWindow != 0 { // the same face in its title bar and on the taskbar
			postMessage.Call(fullWindow, 0x0080, 0, trayIcon.Icon)
			postMessage.Call(fullWindow, 0x0080, 1, trayIcon.Icon)
		}
	}
	tip := fmt.Sprintf("Gloop\nMemory %.0f%%, processor %.0f%%", d.Mem, d.CPU)
	trayIcon.Tip = [128]uint16{}
	copy(trayIcon.Tip[:127], syscall.StringToUTF16(tip))
	trayIcon.Flags = 7
	notifyIcon.Call(1, uintptr(unsafe.Pointer(&trayIcon)))

	if !slow || len(d.Causes) == 0 || registryNumber(ownKey, "Quiet", 0) == 1 {
		return
	}
	m := st.Moments[len(st.Moments)-1]
	if m.Start != toldMoment && m.End-m.Start >= 20_000 && time.Since(toldAt) > 30*time.Minute {
		toldMoment, toldAt = m.Start, time.Now()
		body := "Click to see why."
		if apps := d.Causes[0].Apps; len(apps) > 0 {
			body = apps[0].Name + " is using the most, at " + apps[0].Amount + ". Click to see more."
		}
		if d.Causes[0].Kind == "hung" {
			body = "Click to see what's going on."
		}
		balloon(d.Causes[0].Title, body)
	}
}

func balloon(title, body string) {
	n := trayIcon
	n.Flags = 0x10
	copy(n.InfoTitle[:63], syscall.StringToUTF16(title))
	copy(n.Info[:255], syscall.StringToUTF16(body))
	notifyIcon.Call(1, uintptr(unsafe.Pointer(&n)))
}

func menu(window uintptr, f *flyout, quit func()) {
	m, _, _ := createMenu.Call()
	defer destroyMenu.Call(m)
	add := func(id uintptr, label string, ticked bool) {
		flags := uintptr(0)
		if ticked {
			flags = 8
		}
		appendMenu.Call(m, flags, id, uintptr(unsafe.Pointer(text(label))))
	}
	line := func() { appendMenu.Call(m, 0x800, 0, 0) }
	quiet, starts := registryNumber(ownKey, "Quiet", 0) == 1, startsWithWindows()
	add(1, "Open", false)
	add(2, "Open full view", false)
	line()
	add(3, "Tell me when it's slow", !quiet)
	add(4, "Start with Windows", starts)
	line()
	add(5, "Quit", false)
	var at struct{ X, Y int32 }
	getCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	setForeground.Call(window) // otherwise the menu won't close when you click elsewhere
	choice, _, _ := trackMenu.Call(m, 0x0100|0x0002, uintptr(at.X), uintptr(at.Y), 0, window, 0)
	switch choice {
	case 1:
		f.show()
	case 2:
		f.full()
	case 3:
		v := uint32(1)
		if quiet {
			v = 0
		}
		setRegistryNumber("Quiet", v)
	case 4:
		setStartsWithWindows(!starts)
	case 5:
		quit()
	}
}

func removeTray() {
	if trayIcon.Window != 0 {
		notifyIcon.Call(2, uintptr(unsafe.Pointer(&trayIcon)))
	}
}

// drawIcon draws the jelly's face, small. It fills with memory and turns red
// while it's slow.
func drawIcon(level float64, slow bool) []byte {
	const size, fine = 32, 4 // look at 16 spots in each pixel, for smooth edges
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	edge, empty := [3]float64{27, 36, 71}, [3]float64{255, 227, 232}
	liquid := [3]float64{255, 112, 136}
	if slow {
		liquid = [3]float64{240, 48, 60}
	}
	level = math.Max(0, math.Min(1, level))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var sum [3]float64
			hits := 0.0
			for i := 0; i < fine*fine; i++ {
				px := (float64(x)+(float64(i%fine)+.5)/fine)/size*2 - 1
				py := (float64(y)+(float64(i/fine)+.5)/fine)/size*2 - 1
				// Rounder at the top, flatter at the bottom
				power := 2.1
				if py > .1 {
					power = 3.6
				}
				d := math.Pow(math.Abs(px), power) + math.Pow(math.Abs(py), power)
				if d > .96 {
					continue
				}
				c := empty
				if (1-py)/2 < level {
					c = liquid
				}
				if d > .66 || math.Hypot(math.Abs(px)-.32, (py-.02)*.8) < .15 {
					c = edge
				}
				hits++
				for k := range sum {
					sum[k] += c[k]
				}
			}
			if hits > 0 {
				img.SetNRGBA(x, y, color.NRGBA{uint8(sum[0] / hits), uint8(sum[1] / hits), uint8(sum[2] / hits),
					uint8(hits / (fine * fine) * 255)})
			}
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func fail(err error) {
	messageBox.Call(0, uintptr(unsafe.Pointer(text(err.Error()))), uintptr(unsafe.Pointer(text("Gloop"))), 0x10)
	os.Exit(1)
}
