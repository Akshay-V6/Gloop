//go:build !windows

package main

import (
	"errors"
	"log"

	"github.com/Akshay-V6/gloop/internal/watch"
)

func tray(*watch.Recorder, func([]string), bool, bool) error {
	return errors.New("this only runs on Windows")
}
func showRunning(bool) bool { return false }
func fail(err error)        { log.Fatal(err) }
func moveIn()               {}
