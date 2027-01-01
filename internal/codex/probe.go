package codex

import (
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Keep only a digest of the original login. After a hard stop this
// identifies an exact spent copy even if its profile has moved.
func markProbe(dir string, original []byte) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".spent"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockProbe(f); err == nil {
		hash := sha256.Sum256(original)
		_, err = f.Write(hash[:])
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func recoverProbes(profiles string) {
	root := filepath.Join(filepath.Dir(profiles), ".hotseat-probes")
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		Warn("hotseat: unable to check interrupted Codex probes")
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "codex-limits-") {
			recoverProbe(profiles, filepath.Join(root, entry.Name()))
		}
	}
}

func recoverProbe(profiles, dir string) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return
	}
	path := filepath.Join(dir, ".spent")
	info, err = os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != sha256.Size || info.Mode().Perm()&0077 != 0 {
		return
	}
	marker, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer marker.Close()
	if lockProbe(marker) != nil {
		return // still in use by Hotseat or Codex
	}
	var spent [sha256.Size]byte
	if _, err = io.ReadFull(marker, spent[:]); err != nil {
		return
	}
	auth := filepath.Join(dir, "auth.json")
	info, err = os.Lstat(auth)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return
	}
	fresh, err := os.ReadFile(auth)
	if err != nil || !holdsCredential(fresh) {
		return
	}
	if sha256.Sum256(fresh) != spent {
		if _, err = saveCheckpoint(profiles, spent, fresh); err != nil {
			Warn("hotseat: could not save the login from an interrupted Codex probe")
			return
		}
	}
	// Only a private probe created with our marker and now fully accounted for.
	_ = os.RemoveAll(dir)
}
