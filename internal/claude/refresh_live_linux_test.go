//go:build linux

package claude

// Refreshing the signed-in account also updates the live credentials; refreshing
// anything else, or losing a race with a switch, never does.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newLiveFixture is a refresh fixture whose saved profile "work" is signed in,
// with the live file holding the same token as the profile.
func newLiveFixture(t *testing.T) *refreshFixture {
	t.Helper()
	f := newRefreshFixture(t)
	f.signIn("dev@example.com", "org-work", "uuid-work", "old-access")
	writeJSON(t, filepath.Join(f.profile, "meta.json"), map[string]any{"email": "dev@example.com", "orgUuid": "org-work"})
	writeJSON(t, filepath.Join(f.profile, "oauthAccount.json"), map[string]any{
		"emailAddress": "dev@example.com", "organizationUuid": "org-work", "accountUuid": "uuid-work"})
	other := filepath.Join(f.root, "profiles", "other")
	writeJSON(t, filepath.Join(other, "credentials.json"), refreshCreds("other-access", "other-refresh", refreshNow-2*refreshHour))
	writeJSON(t, filepath.Join(other, "meta.json"), map[string]any{"email": "other@example.com", "orgUuid": "org-work"})
	return f
}

// signIn replaces the live credentials and identity. The token is an expired one,
// so nothing but the account protects it from a newer token.
func (f *refreshFixture) signIn(email, org, uuid, access string) {
	f.t.Helper()
	creds := refreshCreds(access, access+"-refresh", refreshNow-refreshHour)
	creds["mcpOAuth"] = map[string]any{"server": "keep"}
	writeJSON(f.t, f.shared, creds)
	writeJSON(f.t, filepath.Join(f.root, ".claude.json"), map[string]any{"oauthAccount": map[string]any{
		"emailAddress": email, "organizationUuid": org, "accountUuid": uuid}})
}

func (f *refreshFixture) expectLiveUntouched(before string) {
	f.t.Helper()
	if after := readText(f.t, f.shared); after != before {
		f.t.Fatalf("live credentials were touched:\n%s", after)
	}
}

func (f *refreshFixture) expectSavedRotated() {
	f.t.Helper()
	if got := getString(f.stored(), "refreshToken"); got != "new-refresh" {
		f.t.Fatalf("saved refresh token = %q", got)
	}
}

func TestRefreshOfTheSignedInAccountUpdatesTheLiveCredentials(t *testing.T) {
	f := newLiveFixture(t)
	if err := os.Chmod(f.shared, 0o644); err != nil {
		t.Fatal(err)
	}
	// A reader that opened the old file keeps the whole old file: replaced by
	// rename, not rewritten in place.
	reader, err := os.Open(f.shared)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	f.refresh(f.fakeRun(true, "new-access", refreshNow))
	f.expectSavedRotated()
	live := readJSONFile(t, f.shared)
	oauth := getMap(live, "claudeAiOauth")
	if getString(oauth, "accessToken") != "new-access" || getString(oauth, "refreshToken") != "new-refresh" {
		t.Fatalf("live = %v", oauth)
	}
	if getString(getMap(live, "mcpOAuth"), "server") != "keep" {
		t.Fatal("unrelated entries of the live file were dropped")
	}
	info, err := os.Stat(f.shared)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	if opened, err := reader.Stat(); err != nil || os.SameFile(opened, info) {
		t.Fatalf("the live file was rewritten in place (%v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(f.root, ".hotseat-*")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestRefreshOfAnotherProfileNeverTouchesTheLiveCredentials(t *testing.T) {
	for name, signIn := range map[string]func(*refreshFixture){
		"another email":        func(f *refreshFixture) { f.signIn("other@example.com", "org-work", "uuid-other", "other-access") },
		"another organisation": func(f *refreshFixture) { f.signIn("dev@example.com", "org-else", "uuid-work", "else-access") },
		"another account uuid": func(f *refreshFixture) { f.signIn("dev@example.com", "org-work", "uuid-else", "else-access") },
		// The identity file still names this account, but the token is not its.
		"credentials naming another account": func(f *refreshFixture) {
			creds := refreshCreds("else-access", "else-refresh", refreshNow-refreshHour)
			getMap(creds, "claudeAiOauth")["accountUuid"] = "uuid-else"
			writeJSON(f.t, f.shared, creds)
		},
		"a token saved for another account": func(f *refreshFixture) {
			writeJSON(f.t, f.shared, refreshCreds("other-access", "other-refresh", refreshNow-2*refreshHour))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLiveFixture(t)
			signIn(f)
			before := readText(t, f.shared)
			f.refresh(f.fakeRun(true, "new-access", refreshNow))
			f.expectSavedRotated()
			f.expectLiveUntouched(before)
			if _, err := os.Stat(filepath.Join(f.root, "profiles", ".activation.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refreshing another profile must not contend with a switch")
			}
		})
	}
}

func TestRefreshDoesNotSignInAMachineThatIsSignedOut(t *testing.T) {
	f := newLiveFixture(t)
	if err := os.Remove(f.shared); err != nil {
		t.Fatal(err)
	}
	f.refresh(f.fakeRun(true, "new-access", refreshNow))
	f.expectSavedRotated()
	if _, err := os.Stat(f.shared); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("live credentials were created")
	}
}

func TestRefreshLeavesALiveTokenThatIsNewer(t *testing.T) {
	f := newLiveFixture(t)
	writeJSON(t, f.shared, refreshCreds("session-access", "session-refresh", refreshNow+9*refreshHour))
	before := readText(t, f.shared)
	f.refresh(f.fakeRun(true, "new-access", refreshNow))
	f.expectLiveUntouched(before)
}

func TestRefreshLosesToASwitchMadeWhileTheCLIRuns(t *testing.T) {
	f := newLiveFixture(t)
	writeJSON(t, filepath.Join(HomeDir(), ".claude.json"), map[string]any{})
	rotate := f.fakeRun(true, "new-access", refreshNow)
	var before string
	f.refresh(func(cmd *exec.Cmd) error {
		f.signIn("other@example.com", "org-work", "uuid-other", "other-access")
		before = readText(t, f.shared)
		return rotate(cmd)
	})
	f.expectSavedRotated()
	f.expectLiveUntouched(before)
}

// The account changes after the refresh has decided to update the live file and
// is waiting for the lock a switch holds.
func TestRefreshChecksTheAccountAgainOnceItHoldsTheLock(t *testing.T) {
	f := newLiveFixture(t)
	profiles := filepath.Join(f.root, "profiles")
	activation, err := lockSwitchFile(profiles, ".activation.lock", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Refresh(f.backend, "work", f.opts(f.fakeRun(true, "new-access", refreshNow)))
		done <- err
	}()
	for deadline := time.Now().Add(4 * time.Second); getString(f.stored(), "accessToken") != "new-access"; {
		if time.Now().After(deadline) {
			t.Fatal("the profile was never stored")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // now waiting for activation
	// A switch must be able to take the profile lock meanwhile, or the two would
	// block each other.
	profile, err := lockSwitchFile(f.profile, ".lock", time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("refresh waits for activation while holding the profile: %v", err)
	}
	profile.release()
	f.signIn("other@example.com", "org-work", "uuid-other", "other-access")
	before := readText(t, f.shared)
	activation.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.expectLiveUntouched(before)
}

// changingStore signs another account in just before the nth look at the live file.
type changingStore struct {
	*LinuxBackend
	looks  int
	at     int
	change func()
}

func (s *changingStore) profiles() ([]Account, error) {
	if s.looks++; s.looks == s.at {
		defer s.change()
	}
	return s.LinuxBackend.profiles()
}

// `claude auth login` takes no Hotseat lock, so the account can change while the
// replacement file is being written.
func TestRefreshChecksTheAccountAgainBeforeTheRename(t *testing.T) {
	f := newLiveFixture(t)
	var before string
	store := &changingStore{LinuxBackend: f.backend, at: 2, change: func() {
		f.signIn("other@example.com", "org-work", "uuid-other", "other-access")
		before = readText(t, f.shared)
	}}
	if _, err := Refresh(store, "work", f.opts(f.fakeRun(true, "new-access", refreshNow))); err != nil {
		t.Fatal(err)
	}
	if before == "" {
		t.Fatal("the account never changed")
	}
	f.expectSavedRotated()
	f.expectLiveUntouched(before)
	if left, _ := filepath.Glob(filepath.Join(f.root, ".hotseat-*")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestRefreshReportsAMissedLiveUpdateAndTheNextOneMakesIt(t *testing.T) {
	f := newLiveFixture(t)
	var warnings []string
	previous := Warn
	Warn = func(msg string) { warnings = append(warnings, msg) }
	t.Cleanup(func() { Warn = previous })
	lock := filepath.Join(f.root, "profiles", ".activation.lock")
	if err := os.Symlink("elsewhere", lock); err != nil { // refused at once
		t.Fatal(err)
	}
	before := readText(t, f.shared)
	if out := f.refresh(f.fakeRun(true, "new-access", refreshNow)); !out.Refreshed {
		t.Fatalf("got %+v", out)
	}
	f.expectSavedRotated()
	f.expectLiveUntouched(before)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "live credentials") || strings.Contains(warnings[0], "new-") {
		t.Fatalf("warnings = %q", warnings)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if out := f.refresh(nil); out.Source != "fresh" {
		t.Fatalf("got %+v", out)
	}
	if got := getString(getMap(readJSONFile(t, f.shared), "claudeAiOauth"), "refreshToken"); got != "new-refresh" {
		t.Fatalf("live refresh token = %q", got)
	}
}
