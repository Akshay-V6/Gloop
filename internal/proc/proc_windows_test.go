package proc

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// These start, read and close real programs.

func TestMain(m *testing.M) {
	if os.Getenv("WIS_SLEEP") != "" {
		block := make([]byte, 64<<20)
		for i := range block {
			block[i] = 1
		}
		time.Sleep(time.Minute)
		_ = block[0]
		return
	}
	os.Exit(m.Run())
}

func start(t *testing.T, name string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	return cmd
}

func find(t *testing.T, s System, pid int) (Process, *Snapshot, bool) {
	t.Helper()
	snap, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range snap.Procs {
		if p.PID == uint32(pid) {
			return p, snap, true
		}
	}
	return Process{}, snap, false
}

func TestReadAndStop(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	cmd := start(t, exe, "WIS_SLEEP=1")
	time.Sleep(2 * time.Second)
	p, snap, ok := find(t, s, cmd.Process.Pid)
	if !ok {
		t.Fatal("didn't see the program")
	}
	if p.Name != filepath.Base(exe) || filepath.Base(p.Path) != filepath.Base(exe) {
		t.Errorf("name %q, path %q", p.Name, p.Path)
	}
	if p.Mem < 60<<20 || p.Mem > 400<<20 {
		t.Errorf("it holds 64 MB, but read %d MB", p.Mem>>20)
	}
	if p.Parent != uint32(os.Getpid()) || p.Created == 0 {
		t.Errorf("parent %d, created %d", p.Parent, p.Created)
	}
	if snap.TotalMem == 0 || snap.FreeMem == 0 || snap.FreeMem > snap.TotalMem || snap.Idle+snap.Busy == 0 {
		t.Errorf("system totals look wrong: %+v", []uint64{snap.TotalMem, snap.FreeMem, snap.Idle, snap.Busy})
	}

	if err := s.Stop(ID{p.PID, p.Created + 1}); err != ErrGone {
		t.Fatalf("stopped the wrong process: %v", err)
	}
	if _, _, ok := find(t, s, cmd.Process.Pid); !ok {
		t.Fatal("it closed without the right identity")
	}
	if err := s.Stop(p.ID); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if err := s.Stop(p.ID); err != ErrGone {
		t.Fatalf("second stop: %v", err)
	}
}

func TestAskToClose(t *testing.T) {
	if os.Getenv("WIS_WINDOWS") == "" {
		t.Skip("needs a desktop; set WIS_WINDOWS=1")
	}
	s, _ := New()
	cmd := start(t, "notepad.exe")
	time.Sleep(3 * time.Second)
	p, snap, _ := find(t, s, cmd.Process.Pid)
	open := 0
	for _, w := range snap.Windows {
		if w.PID == p.PID {
			open++
		}
	}
	if open != 1 {
		t.Fatalf("saw %d windows", open)
	}
	if p.Title == "" {
		t.Log("no title in the file's details")
	}
	if err := s.AskToClose([]ID{p.ID}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("it stayed open")
	}
}
