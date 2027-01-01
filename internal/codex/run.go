package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Result is what a finished subprocess left behind.
type Result struct {
	Code   int
	Stdout string
	Stderr string
}

// Runner runs argv to completion with the given environment (nil inherits the
// parent's) and captures its output. A non-zero exit is a Result, not an error;
// the error is for a command that could not run or ran out of time.
type Runner func(ctx context.Context, argv []string, env []string) (Result, error)

// Caller runs argv attached to the user's terminal, for interactive logins, and
// returns its exit code.
type Caller func(ctx context.Context, argv []string, env []string) (int, error)

// RunCommand is the Runner used when none is injected.
func RunCommand(ctx context.Context, argv []string, env []string) (Result, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Once the command has exited (or the context killed it), stop waiting for
	// the output pipes after this long. Without it a grandchild that inherited
	// the pipes holds Run open past the deadline, which is how a probe with a
	// 45-second timeout could hang the TUI indefinitely.
	cmd.WaitDelay = pipeWaitDelay
	err := cmd.Run()
	result := Result{Code: -1, Stdout: stdout.String(), Stderr: stderr.String()}
	if cmd.ProcessState != nil {
		result.Code = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil {
			return result, fmt.Errorf("%s timed out: %w", argv[0], ctx.Err())
		}
		if errors.As(err, &exit) || errors.Is(err, exec.ErrWaitDelay) {
			// A non-zero exit is a Result. So is a clean exit whose pipes were
			// left open by a grandchild: the command itself finished.
			return result, nil
		}
		return result, err
	}
	return result, nil
}

// pipeWaitDelay is how long RunCommand keeps reading a finished command's
// output pipes before giving up on whatever still holds them.
const pipeWaitDelay = time.Second

// CallCommand is the Caller used when none is injected: stdin, stdout and
// stderr are the user's own.
func CallCommand(ctx context.Context, argv []string, env []string) (int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// environWithout copies the process environment, dropping the named variables.
// The process environment itself is never mutated.
func environWithout(names ...string) []string {
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !drop[key] {
			env = append(env, entry)
		}
	}
	return env
}

// isolatedEnv is the parent environment pointed at another CODEX_HOME.
func isolatedEnv(home string) []string {
	return append(environWithout("CODEX_HOME"), "CODEX_HOME="+home)
}

// envValue reads one variable from an environment slice; "" when unset.
func envValue(env []string, name string) string {
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value
		}
	}
	return ""
}

// atomicCopy writes source's bytes to target through a temporary file in the
// same directory, so a reader never sees a half-written credential.
func atomicCopy(source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	payload, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return atomicWrite(target, payload)
}

func atomicWrite(target string, payload []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(target), ".auth-")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(payload); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, target)
}

// preserveRefreshed returns whether the caller may discard the temporary home.
// It copies a credential back to where it came from when the probe
// rotated it. original is what the probe's copy started from.
//
// A probe runs Codex against a throwaway copy, and Codex refreshes the token in
// place. OpenAI rotates the refresh token on every refresh and revokes the
// previous one, so a rotated credential left in the copy is not a lost reading:
// it locks the account out until the user signs in again. It is therefore
// written back whether or not the probe itself succeeded.
//
// A probe can take a minute and a half, and source can change meanwhile: the
// user switches account, signs in again, or a session refreshes it. An unrotated
// copy is therefore never written, and a rotated one never replaces a different
// account or a newer credential.
func preserveRefreshed(temporary, source, profilesDir string, original []byte) bool {
	fresh, err := os.ReadFile(temporary)
	if err != nil || bytes.Equal(fresh, original) {
		return true
	}
	if !holdsCredential(fresh) {
		// Codex rewrites auth.json in place, so one killed at the deadline can
		// leave half a file. The stored credential is the better copy.
		Warn(fmt.Sprintf("hotseat: the Codex probe left an incomplete credential; keeping %s", source))
		return true
	}
	receipt, err := checkpoint(profilesDir, original, fresh)
	if err != nil {
		// Even when durable staging fails, the original probe directory
		// remains private and outside the system temporary directory.
		return saveRotation(temporary, source, profilesDir, original, fresh)
	}
	if saveRotation(receipt, source, profilesDir, original, fresh) {
		_ = os.Remove(receipt)
	}
	return true
}

func saveRotation(temporary, source, profilesDir string, original, fresh []byte) bool {
	guard, err := activationLock(profilesDir)
	if err != nil {
		Warn(fmt.Sprintf("hotseat: could not lock the profiles; the refreshed credential is still at %s", temporary))
		return false
	}
	defer guard.Close()
	current, err := os.ReadFile(source)
	if err != nil {
		Warn(fmt.Sprintf("hotseat: could not read the original login; the refreshed credential is still at %s", temporary))
		return false
	}
	target := source
	if !bytes.Equal(current, original) {
		now, rotated := describe(current), describe(fresh)
		if now.AccountID == rotated.AccountID && now.Email == rotated.Email {
			if !refreshedAfter(rotated, now) {
				return true
			}
		} else if target = profileHolding(profilesDir, original); target == "" {
			Warn(fmt.Sprintf("hotseat: the account changed; the refreshed credential is still at %s", temporary))
			return false
		}
	}
	if err := atomicWrite(target, fresh); err != nil {
		Warn(fmt.Sprintf("hotseat: write-back failed; the refreshed credential is still at %s", temporary))
		return false
	}
	// Compare skips the saved twin of the live login. Update that twin only
	// while it still holds the exact spent credential, never a newer one.
	live := filepath.Join(filepath.Dir(profilesDir), "auth.json")
	if target == live {
		if twin := profileHolding(profilesDir, original); twin != "" {
			if err := atomicWrite(twin, fresh); err != nil {
				Warn("hotseat: could not update the matching saved profile")
				return false
			}
		}
	} else if old, err := os.ReadFile(live); err == nil && bytes.Equal(old, original) {
		if err := atomicWrite(live, fresh); err != nil {
			Warn("hotseat: could not update the matching live login")
			return false
		}
	}
	return true
}

// holdsCredential reports whether raw is a complete auth.json that can sign in.
func holdsCredential(raw []byte) bool {
	var stored map[string]any
	if json.Unmarshal(raw, &stored) != nil {
		return false
	}
	tokens, _ := stored["tokens"].(map[string]any)
	return truthy(tokens["refresh_token"]) || truthy(stored["OPENAI_API_KEY"])
}

// refreshedAfter reports whether a was refreshed later than b. It is false when
// either credential does not say.
func refreshedAfter(a, b Described) bool {
	at, errA := time.Parse(time.RFC3339Nano, a.LastRefresh)
	bt, errB := time.Parse(time.RFC3339Nano, b.LastRefresh)
	return errA == nil && errB == nil && at.After(bt)
}

// profileHolding is the auth.json of the saved profile whose credential is
// exactly payload, or "".
func profileHolding(profilesDir string, payload []byte) string {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		path := filepath.Join(profilesDir, entry.Name(), "auth.json")
		if raw, err := os.ReadFile(path); err == nil && bytes.Equal(raw, payload) {
			return path
		}
	}
	return ""
}

// copyCredential copies a credential into a probe home, readable only by its
// owner, and returns the bytes copied.
func copyCredential(source, target string) ([]byte, error) {
	payload, err := os.ReadFile(source)
	if err != nil {
		return nil, err
	}
	return payload, os.WriteFile(target, payload, 0o600)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// Warn reports a failure that must not abort the caller but must not vanish
// either, such as a rotated token that could not be written back to its
// profile. The default writes to stderr; the TUI may replace it.
var Warn = func(msg string) { fmt.Fprintln(os.Stderr, msg) }
