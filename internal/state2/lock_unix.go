//go:build unix

package state2

import (
	"errors"
	"os"
	"syscall"
)

// lock takes an exclusive advisory lock on the journal file, without
// waiting: ErrInUse when another open file holds it. The kernel drops it
// when the file is closed or the process ends, so a crash leaves nothing
// to clear.
func lock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // a file descriptor fits an int
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrInUse
	}
	return err
}
