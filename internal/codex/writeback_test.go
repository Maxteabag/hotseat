package codex

// A probe runs for up to a minute and a half on a copy of a credential. These
// cover what may have happened to the original by the time the copy comes back.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

const probeOK = `{"type":"turn.completed"}` + "\n"

// dated is a credential with a distinguishable refresh token and refresh time.
func dated(email, account, token, lastRefresh string) []byte {
	var stored map[string]any
	_ = json.Unmarshal(credential(email, account), &stored)
	stored["tokens"].(map[string]any)["refresh_token"] = token
	stored["last_refresh"] = lastRefresh
	raw, _ := json.Marshal(stored)
	return raw
}

type writebackFixture struct {
	*profilesFixture
	warnings []string
}

// newWritebackFixture has "live" saved, current and live, and "new" saved.
func newWritebackFixture(t *testing.T) *writebackFixture {
	t.Helper()
	f := &writebackFixture{profilesFixture: newProfilesFixture(t)}
	f.profiles.HTTP = jsonClient(`{"available_count":0,"credits":[]}`)
	f.original = dated("live@example.com", "live", "first", "2026-01-01T00:00:00Z")
	f.write(f.profiles.AuthFile(), f.original)
	f.write(f.saved("live"), f.original)
	f.write(f.saved("new"), credential("new@example.com", "new"))
	f.write(f.profiles.CurrentProfileFile(), []byte("live"))
	previous := Warn
	Warn = func(msg string) { f.warnings = append(f.warnings, msg) }
	t.Cleanup(func() { Warn = previous })
	return f
}

func (f *writebackFixture) saved(name string) string {
	return filepath.Join(f.profiles.ProfilesDir(), name, "auth.json")
}

// probeLive probes the live credential; meanwhile runs while Codex would, and
// what it returns, when not nil, is what Codex leaves in the probe's copy.
func (f *writebackFixture) probeLive(meanwhile func() []byte, err error) {
	f.t.Helper()
	f.profiles.Run = func(_ context.Context, _, env []string) (Result, error) {
		if left := meanwhile(); left != nil {
			f.write(filepath.Join(envValue(env, "CODEX_HOME"), "auth.json"), left)
		}
		return Result{Stdout: probeOK}, err
	}
	f.profiles.ProbeCredentials(context.Background(), f.profiles.AuthFile(), "")
}

func (f *writebackFixture) expect(path string, want []byte, why string) {
	f.t.Helper()
	if got := f.read(path); !bytes.Equal(got, want) {
		f.t.Fatalf("%s\n got %s\nwant %s", why, got, want)
	}
}

func TestSwitchDuringAProbeIsNotUndone(t *testing.T) {
	f := newWritebackFixture(t)
	f.probeLive(func() []byte {
		if err := f.profiles.Switch("new"); err != nil {
			t.Fatal(err)
		}
		return nil
	}, nil)
	f.expect(f.profiles.AuthFile(), credential("new@example.com", "new"), "the probe put the previous account back")
}

func TestTokenRotatedDuringASwitchReachesItsOwnProfile(t *testing.T) {
	f := newWritebackFixture(t)
	rotated := dated("live@example.com", "live", "second", "2026-01-02T00:00:00Z")
	f.probeLive(func() []byte {
		if err := f.profiles.Switch("new"); err != nil {
			t.Fatal(err)
		}
		return rotated
	}, nil)
	f.expect(f.profiles.AuthFile(), credential("new@example.com", "new"), "the probe put the previous account back")
	f.expect(f.saved("live"), rotated, "the profile kept a revoked token")
}

func TestRotatedTokenWithNowhereToGoIsReported(t *testing.T) {
	f := newWritebackFixture(t)
	other := credential("other@example.com", "other")
	f.write(f.saved("live"), credential("live@example.com", "older"))
	f.probeLive(func() []byte {
		f.write(f.profiles.AuthFile(), other)
		return dated("live@example.com", "live", "second", "2026-01-02T00:00:00Z")
	}, nil)
	f.expect(f.profiles.AuthFile(), other, "another account's credential was overwritten")
	if len(f.warnings) != 1 {
		t.Fatalf("a lost token must be reported once, got %q", f.warnings)
	}
}

func TestSignInDuringAProbeIsKept(t *testing.T) {
	signedIn := dated("live@example.com", "live", "signed-in", "2026-01-03T00:00:00Z")
	for name, left := range map[string][]byte{
		"copy unchanged": nil,
		"copy rotated":   dated("live@example.com", "live", "second", "2026-01-02T00:00:00Z"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newWritebackFixture(t)
			f.probeLive(func() []byte {
				f.write(f.profiles.AuthFile(), signedIn)
				return left
			}, nil)
			f.expect(f.profiles.AuthFile(), signedIn, "the probe replaced a newer sign-in")
		})
	}
}

func TestHalfWrittenCredentialIsNotStored(t *testing.T) {
	for _, left := range []string{"", `{"auth_mode":"chatgpt","tokens":{"refresh_tok`, "{}"} {
		f := newWritebackFixture(t)
		f.probeLive(func() []byte { return []byte(left) }, errors.New("codex timed out"))
		f.expect(f.profiles.AuthFile(), f.original, "a killed probe damaged the credential")
		if len(f.warnings) != 1 {
			t.Fatalf("%q: warnings = %q", left, f.warnings)
		}
	}
}

func TestSwitchKeepsATokenThePinnedSessionRefreshed(t *testing.T) {
	f := newWritebackFixture(t)
	// A session pinned to the profile uses it as CODEX_HOME and refreshes it there.
	refreshed := dated("live@example.com", "live", "second", "2026-01-02T00:00:00Z")
	f.write(f.saved("live"), refreshed)
	if err := f.profiles.Switch("new"); err != nil {
		t.Fatal(err)
	}
	f.expect(f.saved("live"), refreshed, "the revoked live token replaced the refreshed one")
}

func TestRecoveryOnlyReplacesTheSpentBytes(t *testing.T) {
	f := newWritebackFixture(t)
	fresh := dated("live@example.com", "live", "next", "2026-01-02T00:00:00Z")
	newer := dated("live@example.com", "live", "newest", "2026-01-03T00:00:00Z")
	d := f.profiles.ProfilesDir()
	if _, err := checkpoint(d, f.original, fresh); err != nil {
		t.Fatal(err)
	}
	f.write(f.profiles.AuthFile(), newer)
	if err := recoverBeforeRead(d); err != nil {
		t.Fatal(err)
	}
	f.expect(f.profiles.AuthFile(), newer, "the live session had moved on")
	f.expect(f.saved("live"), fresh, "the twin still held the spent login")
	if err := recoverBeforeRead(d); err != nil {
		t.Fatal(err)
	}
	f.expect(f.profiles.AuthFile(), newer, "a second recovery changed the live login")
}

func TestActiveProbeIsSkippedAndConflictingIdentityIsKeptAside(t *testing.T) {
	f := newWritebackFixture(t)
	profiles := f.profiles.ProfilesDir()
	dir := filepath.Join(f.home, ".hotseat-probes", "codex-limits-fixture")
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	marker, err := markProbe(dir, f.original)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Close()
	f.write(filepath.Join(dir, "auth.json"), dated("other@example.com", "other", "second", "2026-01-02T00:00:00Z"))
	if err := recoverBeforeRead(profiles); err != nil {
		t.Fatal(err)
	}
	if !isDir(dir) || isDir(recoveryDir(profiles)) {
		t.Fatal("took a copy from a running probe")
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := recoverBeforeRead(profiles); err != nil {
		t.Fatal(err)
	}
	f.expect(f.profiles.AuthFile(), f.original, "a different account changed the current login")
	files, err := filepath.Glob(filepath.Join(recoveryDir(profiles), "*.json"))
	if err != nil || len(files) != 1 || len(f.warnings) == 0 {
		t.Fatal("expected conflicting recovery file and warning")
	}
}
