package proc

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	ntdll    = syscall.NewLazyDLL("ntdll.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	user32   = syscall.NewLazyDLL("user32.dll")
	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	version  = syscall.NewLazyDLL("version.dll")

	ntQuerySystemInformation = ntdll.NewProc("NtQuerySystemInformation")
	getSystemTimes           = kernel32.NewProc("GetSystemTimes")
	globalMemoryStatusEx     = kernel32.NewProc("GlobalMemoryStatusEx")
	queryImageName           = kernel32.NewProc("QueryFullProcessImageNameW")
	processIDToSession       = kernel32.NewProc("ProcessIdToSessionId")
	enumWindows              = user32.NewProc("EnumWindows")
	enumChildWindows         = user32.NewProc("EnumChildWindows")
	isWindowVisible          = user32.NewProc("IsWindowVisible")
	isHungAppWindow          = user32.NewProc("IsHungAppWindow")
	getWindowTextLength      = user32.NewProc("GetWindowTextLengthW")
	getWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	getClassName             = user32.NewProc("GetClassNameW")
	getForegroundWindow      = user32.NewProc("GetForegroundWindow")
	postMessage              = user32.NewProc("PostMessageW")
	dwmGetWindowAttribute    = dwmapi.NewProc("DwmGetWindowAttribute")
	fileVersionSize          = version.NewProc("GetFileVersionInfoSizeW")
	fileVersionInfo          = version.NewProc("GetFileVersionInfoW")
	verQueryValue            = version.NewProc("VerQueryValueW")
)

const (
	queryLimited       = 0x1000
	terminate          = 0x0001
	synchronize        = 0x100000
	wmClose            = 0x0010
	dwmCloaked         = 14
	diskPerformance    = 0x70020
	statusLengthWrong  = 0xC0000004
	processInformation = 5
	stillActive        = 259
)

// rawProcess is SYSTEM_PROCESS_INFORMATION on 64-bit Windows. One call returns
// every process, which is far cheaper than opening each of them in turn.
type rawProcess struct {
	Next             uint32
	Threads          uint32
	PrivateSet       int64
	HardFaults       uint32
	_                uint32
	_                uint64
	Created          int64
	User             int64
	Kernel           int64
	NameLen, NameMax uint16
	_                uint32
	NamePtr          *uint16
	_                uint64
	PID              uintptr
	Parent           uintptr
	Handles          uint32
	Session          uint32
	_                [5]uint64 // unique key, peak and current virtual size, page faults, peak set
	WorkingSet       uint64
	_                [7]uint64 // pool, page file and private page counts
	_                [3]uint64 // operation counts
	Read             uint64
	Write            uint64
	Other            uint64
}

type details struct{ name, path, title string }

type windowsSystem struct {
	mu     sync.Mutex
	buf    []byte
	known  map[ID]details
	titles map[string]string
	self   uint32
	sess   uint32
	dir    string
	disk   syscall.Handle
}

func New() (System, error) {
	if unsafe.Sizeof(rawProcess{}) != 256 {
		return nil, errors.New("this build does not match 64-bit Windows")
	}
	s := &windowsSystem{
		buf: make([]byte, 1<<20), known: map[ID]details{}, titles: map[string]string{},
		self: uint32(os.Getpid()), dir: os.Getenv("SystemRoot"),
	}
	if s.dir == "" {
		s.dir = `C:\Windows`
	}
	s.disk = openDisk(s.dir)
	processIDToSession.Call(uintptr(s.self), uintptr(unsafe.Pointer(&s.sess)))
	return s, nil
}

func (s *windowsSystem) Read() (*Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := &Snapshot{Cores: runtime.NumCPU(), Self: s.self, Session: s.sess, WindowsDir: s.dir}

	var idle, kernel, user syscall.Filetime
	getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	snap.Idle = ticks(idle)
	snap.Busy = ticks(kernel) + ticks(user) - snap.Idle // kernel time includes idle time

	mem := struct {
		Len, Load   uint32
		Total, Free uint64
		_           [5]uint64
	}{}
	mem.Len = uint32(unsafe.Sizeof(mem))
	globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem)))
	snap.TotalMem, snap.FreeMem = mem.Total, mem.Free

	snap.DiskIdle, snap.DiskClock = diskTimes(s.disk)

	if err := s.readProcesses(snap); err != nil {
		return nil, err
	}
	snap.Windows = visibleWindows()
	front, _, _ := getForegroundWindow.Call()
	for _, w := range snap.Windows {
		if w.Handle == front {
			snap.Foreground = w.PID
		}
	}
	snap.At = time.Now()
	return snap, nil
}

// openDisk opens the drive Windows is on, only to ask how busy it is. Asking for
// no access to its contents means this works without being an administrator.
func openDisk(dir string) syscall.Handle {
	name, err := syscall.UTF16PtrFromString(`\\.\` + dir[:2])
	if err != nil {
		return syscall.InvalidHandle
	}
	h, err := syscall.CreateFile(name, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return syscall.InvalidHandle
	}
	return h
}

func diskTimes(h syscall.Handle) (idle, clock uint64) {
	if h == syscall.InvalidHandle {
		return 0, 0
	}
	var d struct {
		_     [4]int64 // bytes and time spent on reads and writes
		Idle  int64
		_     [4]uint32 // counts
		Clock int64
		_     uint32
		_     [8]uint16 // name
		_     uint32
	}
	var n uint32
	if err := syscall.DeviceIoControl(h, diskPerformance, nil, 0, (*byte)(unsafe.Pointer(&d)), uint32(unsafe.Sizeof(d)), &n, nil); err != nil || d.Clock <= 0 {
		return 0, 0
	}
	return uint64(d.Idle), uint64(d.Clock)
}

func (s *windowsSystem) readProcesses(snap *Snapshot) error {
	for {
		var need uint32
		r, _, _ := ntQuerySystemInformation.Call(processInformation,
			uintptr(unsafe.Pointer(&s.buf[0])), uintptr(len(s.buf)), uintptr(unsafe.Pointer(&need)))
		if uint32(r) == statusLengthWrong {
			s.buf = make([]byte, max(int(need), len(s.buf))+1<<18)
			continue
		}
		if r != 0 {
			return errors.New("could not read the list of running programs")
		}
		break
	}
	live := make(map[ID]details, len(s.known))
	for off := uint32(0); ; {
		raw := (*rawProcess)(unsafe.Pointer(&s.buf[off]))
		// A program that has exited can stay listed, with no threads, until
		// everything watching it lets go.
		exited := raw.Threads == 0 && raw.Session == s.sess
		if raw.PID != 0 && !exited {
			p := Process{
				ID:     ID{uint32(raw.PID), raw.Created},
				Parent: uint32(raw.Parent), Session: raw.Session,
				CPU: raw.User + raw.Kernel, Mem: uint64(raw.PrivateSet),
				IO: raw.Read + raw.Write, Faults: raw.HardFaults,
			}
			if raw.PrivateSet <= 0 {
				p.Mem = raw.WorkingSet
			}
			d, ok := s.known[p.ID]
			if !ok {
				if raw.NamePtr != nil {
					d.name = syscall.UTF16ToString(unsafe.Slice(raw.NamePtr, raw.NameLen/2))
				}
				d.path = imagePath(p.PID)
				d.title = s.titleOf(d.path)
			}
			live[p.ID] = d
			p.Name, p.Path, p.Title = d.name, d.path, d.title
			snap.Procs = append(snap.Procs, p)
		}
		if raw.Next == 0 {
			break
		}
		off += raw.Next
	}
	s.known = live
	return nil
}

func (s *windowsSystem) AskToClose(ids []ID) error {
	want := map[uint32]bool{}
	for _, id := range ids {
		if h, err := openSame(id, queryLimited); err == nil {
			syscall.CloseHandle(h)
			want[id.PID] = true
		}
	}
	sent, denied := 0, false
	for _, w := range visibleWindows() {
		if !want[w.PID] {
			continue
		}
		if r, _, _ := postMessage.Call(w.Handle, wmClose, 0, 0); r != 0 {
			sent++
		} else {
			denied = true
		}
	}
	switch {
	case sent > 0:
		return nil
	case denied:
		return ErrDenied
	}
	return ErrGone
}

func (s *windowsSystem) Stop(id ID) error {
	h, err := openSame(id, queryLimited|terminate|synchronize)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	if err := syscall.TerminateProcess(h, 1); err != nil {
		return ErrDenied
	}
	syscall.WaitForSingleObject(h, 3000)
	return nil
}

// openSame opens a process and checks it is the one we meant. While the handle
// is open, Windows can't give its number to anything else.
func openSame(id ID, access uint32) (syscall.Handle, error) {
	h, err := syscall.OpenProcess(access, false, id.PID)
	if err != nil {
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return 0, ErrDenied
		}
		return 0, ErrGone
	}
	var created, exited, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil || int64(ticks(created)) != id.Created {
		syscall.CloseHandle(h)
		return 0, ErrGone
	}
	var code uint32
	if syscall.GetExitCodeProcess(h, &code) == nil && code != stillActive {
		syscall.CloseHandle(h)
		return 0, ErrGone
	}
	return h, nil
}

func ticks(f syscall.Filetime) uint64 {
	return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime)
}

func imagePath(pid uint32) string {
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if r, _, _ := queryImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// titleOf reads the name an app gives itself, as Task Manager shows it.
func (s *windowsSystem) titleOf(path string) string {
	if path == "" {
		return ""
	}
	if t, ok := s.titles[path]; ok {
		return t
	}
	t := readTitle(path)
	s.titles[path] = t
	return t
}

func readTitle(path string) string {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	size, _, _ := fileVersionSize.Call(uintptr(unsafe.Pointer(name)), 0)
	if size == 0 {
		return ""
	}
	data := make([]byte, size)
	if r, _, _ := fileVersionInfo.Call(uintptr(unsafe.Pointer(name)), 0, size, uintptr(unsafe.Pointer(&data[0]))); r == 0 {
		return ""
	}
	query := func(q string) (unsafe.Pointer, uint32) {
		var ptr unsafe.Pointer
		var n uint32
		qp, _ := syscall.UTF16PtrFromString(q)
		r, _, _ := verQueryValue.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(qp)),
			uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n)))
		if r == 0 {
			return nil, 0
		}
		return ptr, n
	}
	langs, n := query(`\VarFileInfo\Translation`)
	if langs == nil || n < 4 {
		return ""
	}
	l := unsafe.Slice((*uint16)(langs), 2)
	val, chars := query(`\StringFileInfo\` + hex4(l[0]) + hex4(l[1]) + `\FileDescription`)
	runtime.KeepAlive(data)
	if val == nil || chars == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(unsafe.Slice((*uint16)(val), chars)))
}

func hex4(v uint16) string {
	const d = "0123456789abcdef"
	return string([]byte{d[v>>12], d[v>>8&15], d[v>>4&15], d[v&15]})
}

// Go can only ever make a limited number of callbacks, so these are made once
// and share their results through a lock.
var (
	winMu    sync.Mutex
	winList  []Window
	childPID uint32
	skipPID  uint32

	eachChild = syscall.NewCallback(func(h, _ uintptr) uintptr {
		var pid uint32
		getWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&pid)))
		if pid != 0 && pid != skipPID {
			childPID = pid
			return 0
		}
		return 1
	})
	eachWindow = syscall.NewCallback(func(h, _ uintptr) uintptr {
		if v, _, _ := isWindowVisible.Call(h); v == 0 {
			return 1
		}
		if n, _, _ := getWindowTextLength.Call(h); n == 0 {
			return 1
		}
		var cloaked uint32 // Windows hides some windows without marking them hidden
		if dwmGetWindowAttribute.Find() == nil {
			dwmGetWindowAttribute.Call(h, dwmCloaked, uintptr(unsafe.Pointer(&cloaked)), 4)
		}
		var pid uint32
		getWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&pid)))
		// Store apps live inside a frame that belongs to Windows. Look for the real owner.
		class := make([]uint16, 64)
		getClassName.Call(h, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
		if syscall.UTF16ToString(class) == "ApplicationFrameWindow" {
			childPID, skipPID = 0, pid
			enumChildWindows.Call(h, eachChild, 0)
			if childPID != 0 {
				pid = childPID
			}
		}
		// 2 means "on another virtual desktop or suspended by the shell", which is still open.
		if cloaked != 0 && cloaked != 2 {
			return 1
		}
		hung, _, _ := isHungAppWindow.Call(h)
		winList = append(winList, Window{Handle: h, PID: pid, Hung: hung != 0})
		return 1
	})
)

func visibleWindows() []Window {
	winMu.Lock()
	defer winMu.Unlock()
	winList = nil
	enumWindows.Call(eachWindow, 0)
	return winList
}
