// Gloop remembers what your PC was doing, so you can find out what
// slowed it down, and closes apps you don't need once you say yes.
package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/Akshay-V6/gloop/internal/demo"
	"github.com/Akshay-V6/gloop/internal/proc"
	"github.com/Akshay-V6/gloop/internal/watch"
)

func main() {
	debug.SetGCPercent(30) // use less memory for a little more work
	showDemo := flag.Bool("demo", false, "show a made-up computer")
	hidden := flag.Bool("hidden", false, "start next to the clock without opening")
	flag.Parse()
	if showRunning(*showDemo) {
		return
	}
	if err := run(*showDemo, *hidden); err != nil {
		fail(err)
	}
}

func run(showDemo, hidden bool) error {
	var sys proc.System
	var rec *watch.Recorder
	save := func([]string) {}
	if showDemo {
		pc := demo.New()
		sys, rec = pc, watch.New(pc, nil)
		pc.Past(rec.Add)
	} else {
		var err error
		if sys, err = proc.New(); err != nil {
			return err
		}
		moveIn()
		file, err := keepFile()
		if err != nil {
			return err
		}
		var keep []string
		if b, err := os.ReadFile(file); err == nil {
			json.Unmarshal(b, &keep)
		}
		rec = watch.New(sys, keep)
		save = func(k []string) {
			b, _ := json.MarshalIndent(k, "", "  ")
			os.WriteFile(file, b, 0o600)
		}
	}
	if err := rec.Tick(); err != nil {
		return err
	}
	go func() {
		for range time.Tick(2 * time.Second) {
			rec.Tick() // one missed reading only leaves a small gap
		}
	}()
	return tray(rec, save, showDemo, hidden)
}

// keepFile is where the apps you chose to keep are remembered.
func keepFile() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "Gloop")
	return filepath.Join(dir, "keep.json"), os.MkdirAll(dir, 0o700)
}
