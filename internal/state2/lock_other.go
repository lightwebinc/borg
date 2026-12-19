//go:build !unix

package state2

import "os"

// lock is a no-op where there is no flock: borg runs on unix systems.
func lock(*os.File) error { return nil }
