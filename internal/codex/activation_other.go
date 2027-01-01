//go:build !unix

package codex

import "os"

func activationLock(string) (*os.File, error) {
	return nil, fail("Codex activation locking is unsupported on this platform")
}

func lockProbe(*os.File) error {
	return fail("Codex probe locking is unsupported on this platform")
}
