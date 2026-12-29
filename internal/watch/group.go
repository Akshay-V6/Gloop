package watch

import (
	"strings"

	"github.com/Akshay-V6/gloop/internal/proc"
)

// An app is every process started from the same file. Chrome is one app to a
// person, even when it is thirty processes to Windows.
type app struct {
	key, name string
	exe       string
	procs     []proc.Process
	windows   int
	hung      bool
	front     bool
	protected string // why it can't be closed, or empty
}

const webview = "msedgewebview2.exe"

func group(s *proc.Snapshot) map[string]*app {
	byPID := make(map[uint32]proc.Process, len(s.Procs))
	for _, p := range s.Procs {
		byPID[p.PID] = p
	}
	apps := map[string]*app{}
	owner := map[uint32]*app{}
	for _, p := range s.Procs {
		o := hostOf(p, byPID)
		key := strings.ToLower(o.Path)
		if key == "" {
			key = strings.ToLower(o.Name)
		}
		a := apps[key]
		if a == nil {
			a = &app{key: key, name: displayName(o), exe: strings.ToLower(o.Name)}
			apps[key] = a
		}
		a.procs = append(a.procs, p)
		if a.protected == "" {
			a.protected = protection(p, s)
			if k, ok := known[a.exe]; ok && a.protected != "" && fromWindows(o, s) {
				a.name, a.protected = k.name, k.job
			}
		}
		owner[p.PID] = a
	}
	for _, w := range s.Windows {
		if a := owner[w.PID]; a != nil {
			a.windows++
			a.hung = a.hung || w.Hung
		}
	}
	if a := owner[s.Foreground]; a != nil {
		a.front = true
	}
	return apps
}

// hostOf finds the app a built-in web page belongs to. Teams, Outlook and others
// share Edge's web view, which would otherwise look like one mystery app.
func hostOf(p proc.Process, byPID map[uint32]proc.Process) proc.Process {
	host := p
	for i := 0; i < 8 && strings.EqualFold(host.Name, webview); i++ {
		parent, ok := byPID[host.Parent]
		// A parent younger than its child is a reused process number.
		if !ok || parent.Created > host.Created {
			return p
		}
		host = parent
	}
	return host
}

func displayName(p proc.Process) string {
	if p.Title != "" {
		return p.Title
	}
	n := p.Name
	if strings.HasSuffix(strings.ToLower(n), ".exe") {
		n = n[:len(n)-4]
	}
	if n == "" {
		return "Unknown"
	}
	return n
}

// known puts Windows' own programs in plain words.
var known = map[string]struct{ name, job string }{
	"memory compression": {"Compressed memory", "Windows squeezing memory to fit more in"},
	"svchost.exe":        {"Windows services", "Many small jobs Windows does"},
	"msmpeng.exe":        {"Windows Defender", "Protects your PC from viruses"},
	"dwm.exe":            {"Windows display", "Draws everything on your screen"},
	"explorer.exe":       {"Windows Explorer", "Your desktop, taskbar and folders"},
	"vmmem":              {"Virtual machine", "WSL, Docker or similar. Shut it down there"},
	"vmmemwsl":           {"Linux on Windows (WSL)", "Shut it down from inside"},
	"searchindexer.exe":  {"Windows Search", "Makes searching your files quick"},
	"searchhost.exe":     {"Windows Search", "The search box on your taskbar"},
	"registry":           {"Windows settings store", "Part of Windows"},
	"system":             {"Windows itself", "The core of Windows and its drivers"},
	"tiworker.exe":       {"Windows Update", "Installing updates"},
	"csrss.exe":          {"Windows core", "Part of Windows"},
	"audiodg.exe":        {"Windows sound", "Plays all your audio"},
}

// fromWindows guards against a program that only borrows a Windows name: if we
// can see where it lives, that has to be a place only Windows puts things.
func fromWindows(p proc.Process, s *proc.Snapshot) bool {
	path := strings.ToLower(p.Path)
	win := strings.ToLower(strings.TrimRight(s.WindowsDir, `\`)) + `\`
	return path == "" || strings.HasPrefix(path, win) || strings.Contains(path, `\windows defender\`)
}

var virtualMachines = map[string]bool{
	"virtualboxvm.exe": true, "vboxheadless.exe": true, "vboxsvc.exe": true, "vmware-vmx.exe": true,
	"vmmem": true, "vmmemwsl": true, "vmwp.exe": true, "qemu-system-x86_64.exe": true,
}

// protection says why a process must not be closed. When in doubt it says no:
// the cost of a missing button is small, and the cost of a crash isn't.
func protection(p proc.Process, s *proc.Snapshot) string {
	path := strings.ToLower(p.Path)
	win := strings.ToLower(strings.TrimRight(s.WindowsDir, `\`)) + `\`
	switch {
	case p.PID == s.Self:
		return "This is the app you're looking at"
	case virtualMachines[strings.ToLower(p.Name)]:
		return "Shut it down from inside"
	case p.PID <= 4 || p.Session == 0:
		return "Windows or one of its services"
	case p.Session != s.Session:
		return "Belongs to another person signed in to this PC"
	case path == "":
		return "Windows won't say what this is"
	case strings.HasPrefix(path, win):
		return "Part of Windows"
	case strings.Contains(path, `\windows defender`) || strings.Contains(path, `\microsoft security client\`):
		return "Protects your PC"
	}
	return ""
}

// notes warn about what stops working, where that isn't obvious.
var notes = map[string]string{
	"onedrive.exe": "Your files stop syncing until you open it again.",
	"dropbox.exe":  "Your files stop syncing until you open it again.", "googledrivefs.exe": "Your files stop syncing until you open it again.",
	"discord.exe": "You won't get messages or calls from it.", "slack.exe": "You won't get messages or calls from it.",
	"ms-teams.exe": "You won't get messages or calls from it.", "whatsapp.exe": "You won't get messages or calls from it.",
	"telegram.exe": "You won't get messages or calls from it.",
	"spotify.exe":  "Any music it's playing stops.",
	"node.exe":     "This may be a server you started.", "python.exe": "This may be a script or server you started.",
	"pythonw.exe": "This may be a script or server you started.", "java.exe": "This may be a program or server you started.",
	"javaw.exe": "This may be a program you started.", "ollama.exe": "Local AI models stop working until you open it again.",
	"postgres.exe": "This is a database. Other programs may be using it.", "mongod.exe": "This is a database. Other programs may be using it.",
	"mysqld.exe": "This is a database. Other programs may be using it.", "docker desktop.exe": "Your running containers stop.",
	"com.docker.backend.exe": "Your running containers stop.",
}
