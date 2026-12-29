package main

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	currentUser = 0x80000001
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	ownKey      = `Software\Gloop`
	appName     = "Gloop"
	oldName     = "WhyIsItSlow" // what Gloop was called at first
)

func registryNumber(key, name string, otherwise uint32) uint32 {
	v, n := uint32(0), uint32(4)
	r, _, _ := regGetValue.Call(currentUser, uintptr(unsafe.Pointer(text(key))), uintptr(unsafe.Pointer(text(name))),
		0x10, 0, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&n)))
	if r != 0 {
		return otherwise
	}
	return v
}

func setRegistryNumber(name string, v uint32) {
	regSetKeyValue.Call(currentUser, uintptr(unsafe.Pointer(text(ownKey))), uintptr(unsafe.Pointer(text(name))),
		4, uintptr(unsafe.Pointer(&v)), 4)
}

func startsWithWindows() bool {
	r, _, _ := regGetValue.Call(currentUser, uintptr(unsafe.Pointer(text(runKey))), uintptr(unsafe.Pointer(text(appName))), 2, 0, 0, 0)
	return r == 0
}

func setStartsWithWindows(on bool) {
	if !on {
		regDeleteKeyValue.Call(currentUser, uintptr(unsafe.Pointer(text(runKey))), uintptr(unsafe.Pointer(text(appName))))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	v, err := syscall.UTF16FromString(`"` + exe + `" --hidden`)
	if err != nil {
		return
	}
	regSetKeyValue.Call(currentUser, uintptr(unsafe.Pointer(text(runKey))), uintptr(unsafe.Pointer(text(appName))),
		1, uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2))
}

// moveIn brings over the settings from when Gloop had another name.
func moveIn() {
	if base, err := os.UserConfigDir(); err == nil {
		os.Rename(filepath.Join(base, oldName), filepath.Join(base, appName)) // does nothing if Gloop has its own
	}
	run, old := uintptr(unsafe.Pointer(text(runKey))), uintptr(unsafe.Pointer(text(oldName)))
	if r, _, _ := regGetValue.Call(currentUser, run, old, 2, 0, 0, 0); r == 0 {
		regDeleteKeyValue.Call(currentUser, run, old)
		setStartsWithWindows(true)
	}
}
