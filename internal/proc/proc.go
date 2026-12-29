// Package proc reads what is running and, when told to, closes it.
package proc

import (
	"errors"
	"time"
)

// ID names one process for certain. Windows reuses process numbers, so the
// number alone could point at a different program a moment later.
type ID struct {
	PID     uint32
	Created int64
}

type Process struct {
	ID
	Parent  uint32
	Session uint32
	Name    string // chrome.exe
	Path    string // empty when Windows won't tell us
	Title   string // "Google Chrome", from the file's own details
	CPU     int64  // processor time used so far, in 100 ns units
	Mem     uint64 // bytes of memory that only this process uses
	IO      uint64 // bytes read and written so far
	Faults  uint32 // times it had to wait for memory to come from disk
}

type Window struct {
	Handle uintptr
	PID    uint32
	Hung   bool
}

type Snapshot struct {
	At         time.Time
	Procs      []Process
	Windows    []Window // visible ones only
	Foreground uint32   // process that owns the window in front
	TotalMem   uint64
	FreeMem    uint64
	Idle, Busy uint64 // processor time across all cores since boot
	// How long the disk has had nothing to do, and the clock that was measured
	// with, in 100 ns units. Both are zero when Windows won't say.
	DiskIdle, DiskClock uint64
	Cores               int
	Self                uint32
	Session             uint32
	WindowsDir          string
}

// System is the computer. The demo and the tests use a made-up one.
type System interface {
	Read() (*Snapshot, error)
	// AskToClose does what the X button does. The app may refuse, or ask to save.
	AskToClose(ids []ID) error
	// Stop ends a process at once, only if it is still the same process.
	Stop(id ID) error
}

var (
	ErrGone   = errors.New("already closed")
	ErrDenied = errors.New("Windows refused, usually because the app runs as administrator")
)
