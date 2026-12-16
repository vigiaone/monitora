//go:build unix

package main

import (
	"os"
	"syscall"
)

// lock takes the single-instance lock (flock on <dir>/.lock, the bash version's file, so
// the two never run at once). ok is false when another run holds it.
func lock(path string) (release func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- <dir>/.lock
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}
