//go:build unix

package codex

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Shared with the Host while it publishes a new profile. The file is
// permanent. Only the open file description owns the lock.
func activationLock(profiles string) (*os.File, error) {
	if err := os.MkdirAll(profiles, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(profiles, ".activation.lock")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	current, err := os.Lstat(name)
	held, statErr := f.Stat()
	if err != nil || statErr != nil || !held.Mode().IsRegular() || !os.SameFile(current, held) {
		f.Close()
		return nil, fail("the Codex activation lock changed; try again")
	}
	return f, nil
}
