package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// A quota request's timeout must never cancel saving a login it renewed.
// Only the process-wide stop signal starts the short shutdown allowance.
var stopping atomic.Bool

func ObserveShutdown(ctx context.Context) {
	context.AfterFunc(ctx, func() { stopping.Store(true) })
}

func privateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fail("the Codex recovery directory is not private")
	}
	return nil
}

func recoveryDir(profiles string) string {
	return filepath.Join(filepath.Dir(profiles), ".hotseat-recovery")
}

// Publish the refreshed bytes before waiting on the activation lock. A
// receipt is addressed by the exact credential spent, never by a path
// supplied by a probe, an alias, or just an account's email address.
func checkpoint(profiles string, spent, fresh []byte) (string, error) {
	dir := recoveryDir(profiles)
	if err := privateDir(dir); err != nil {
		return "", err
	}
	name := filepath.Join(dir, fmt.Sprintf("%x-%x.json", sha256.Sum256(spent), sha256.Sum256(fresh)))
	return name, atomicWrite(name, fresh)
}

// Take the lock only if there is work to recover. In particular, a busy
// switch must not keep an ordinary quota probe from starting.
func recoverBeforeRead(profiles string) error {
	entries, err := os.ReadDir(recoveryDir(profiles))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		guard, err := activationLock(profiles)
		if err != nil {
			return err
		}
		defer guard.Close()
		return recoverLocked(profiles)
	}
	return nil
}

// The caller holds the activation lock. A switch may have moved the spent
// credential to a different profile. Update every exact twin, including
// the live login, but never recreate an absent profile or undo a sign-in.
func recoverLocked(profiles string) error {
	dir := recoveryDir(profiles)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	saved, err := os.ReadDir(profiles)
	if err != nil {
		return err
	}
	targets := []string{filepath.Join(filepath.Dir(profiles), "auth.json")}
	for _, profile := range saved {
		if profile.IsDir() && !strings.HasPrefix(profile.Name(), ".") {
			targets = append(targets, filepath.Join(profiles, profile.Name(), "auth.json"))
		}
	}
	for _, entry := range entries {
		spent, sum, ok := strings.Cut(entry.Name(), "-")
		if !ok || len(spent) != 64 || !strings.HasSuffix(sum, ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return fail("unsafe Codex recovery file")
		}
		fresh, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || sum != fmt.Sprintf("%x.json", sha256.Sum256(fresh)) || !holdsCredential(fresh) {
			return fail("incomplete Codex recovery file")
		}
		restored := false
		for _, target := range targets {
			fi, err := os.Lstat(target)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !fi.Mode().IsRegular() {
				continue
			}
			current, err := os.ReadFile(target)
			if err != nil {
				return err
			}
			if bytes.Equal(current, fresh) {
				restored = true
				continue
			}
			if fmt.Sprintf("%x", sha256.Sum256(current)) != spent {
				continue
			}
			old, next := describe(current), describe(fresh)
			if old.AccountID == "" || old.Email == "" || old.AccountID != next.AccountID || old.Email != next.Email {
				return fail("the recovered Codex login does not match the saved account")
			}
			if err := atomicWrite(target, fresh); err != nil {
				return err
			}
			restored = true
		}
		if restored {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}
