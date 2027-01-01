package claude

// Carry a refreshed profile over to the machine-wide default, when they are the
// same account.
//
// Rotation supersedes the old refresh token. If the refreshed profile is also the
// signed-in account, the shared credential file still holds the superseded one,
// and every session reading it would sooner or later need a browser sign-in. The
// file is written only for that account; for any other profile it is never touched.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

var errLiveChanged = errors.New("the live credentials changed while they were being updated")

// sameWhereKnown reports whether every non-empty value is the same one.
func sameWhereKnown(values ...string) bool {
	known := ""
	for _, value := range values {
		if value == "" {
			continue
		}
		if known != "" && value != known {
			return false
		}
		known = value
	}
	return true
}

// liveUpdate returns what the live credential file should become now that a
// profile has been refreshed, or nil when it must be left alone: another account
// is signed in, nobody is, or the live token is already as new as the saved one.
//
// The identity file and the credential file are written separately, so the
// identity alone does not prove whose token is live. The account recorded inside
// the credentials has to agree, and the token must not be another account's.
func liveUpdate(store ProfileStore, alias string) (map[string]any, error) {
	live, err := ReadJSON(filepath.Join(store.Root(), ".credentials.json"))
	if err != nil {
		return nil, err
	}
	saved, err := matchingSaved(store, alias, live)
	if err != nil || saved == nil || ExpiresAt(saved) <= ExpiresAt(live) {
		return nil, err
	}
	live["claudeAiOauth"] = getMap(saved, "claudeAiOauth")
	return live, nil
}

// Both directions must agree on ownership, even after a crash between
// replacing the credentials and the separate identity file.
func matchingSaved(store ProfileStore, alias string, live map[string]any) (map[string]any, error) {
	// A switch in progress (or interrupted) makes the identity unreliable.
	// In particular a session can rotate the new token before recovery.
	if _, err := os.Lstat(filepath.Join(store.ProfilesDir(), ".switching")); !os.IsNotExist(err) && (err != nil || !legacyConfirmed(store)) {
		return nil, err
	}
	liveOauth := getMap(live, "claudeAiOauth")
	if getString(liveOauth, "accessToken") == "" {
		return nil, nil
	}
	config, err := ReadJSON(IdentityFile(store.Root()))
	if err != nil {
		return nil, err
	}
	directory := filepath.Join(store.ProfilesDir(), alias)
	meta, err := ReadJSON(filepath.Join(directory, "meta.json"))
	if err != nil {
		return nil, err
	}
	signedIn := getMap(config, "oauthAccount")
	email, org := getString(meta, "email"), getString(meta, "orgUuid")
	// The same match the account list and Switch use.
	if email == "" || email != getString(signedIn, "emailAddress") || org != getString(signedIn, "organizationUuid") {
		return nil, nil
	}
	identity, err := ReadJSON(filepath.Join(directory, "oauthAccount.json"))
	if err != nil {
		return nil, err
	}
	saved, err := ReadJSON(filepath.Join(directory, "credentials.json"))
	if err != nil {
		return nil, err
	}
	savedOauth := getMap(saved, "claudeAiOauth")
	if !sameWhereKnown(email, getString(identity, "emailAddress")) ||
		!sameWhereKnown(org, getString(identity, "organizationUuid"),
			getString(liveOauth, "organizationUuid"), getString(savedOauth, "organizationUuid")) ||
		!sameWhereKnown(getString(signedIn, "accountUuid"), getString(identity, "accountUuid"),
			getString(liveOauth, "accountUuid"), getString(savedOauth, "accountUuid")) {
		return nil, nil
	}
	// Never move an account backwards: a running session may have rotated the
	// live token itself.
	if getString(savedOauth, "accessToken") == "" {
		return nil, nil
	}
	// Older credentials do not name their account. A switch that failed between
	// its two writes leaves another profile's token under this identity.
	if snap, ok := store.(liveSnapshotter); ok {
		profiles, err := snap.profiles()
		if err != nil {
			return nil, err
		}
		for _, other := range profiles {
			if other.Token == getString(liveOauth, "accessToken") && (other.Email != email || other.OrgUUID != org) {
				return nil, nil
			}
		}
	}
	return saved, nil
}

// syncLive brings the live credentials up to date with a profile that is the
// signed-in account. The caller must not hold the profile lock: Switch takes the
// activation lock first and a profile lock second, and so does this.
func syncLive(store ProfileStore, alias string) error {
	// Refreshing any other profile takes no activation lock at all. This look is
	// unguarded; the decision that counts is made again under both locks.
	if update, err := liveUpdate(store, alias); err != nil || update == nil {
		return err
	}
	deadline := time.Now().Add(activationWait)
	activation, err := lockSwitchFile(store.ProfilesDir(), ".activation.lock", deadline)
	if err != nil {
		return err
	}
	defer activation.release()
	profile, err := lockSwitchFile(filepath.Join(store.ProfilesDir(), alias), ".lock", deadline)
	if err != nil {
		return err
	}
	defer profile.release()

	update, err := liveUpdate(store, alias)
	if err != nil || update == nil {
		return err
	}
	payload, err := json.MarshalIndent(update, "", "  ")
	if err != nil {
		return err
	}
	// The locks keep out Switch, not Claude Code: a session can rotate the token
	// and `claude auth login` can sign in someone else. So look once more when the
	// new file is ready and only the rename is left.
	err = writePrivateIf(filepath.Join(store.Root(), ".credentials.json"), payload, func() error {
		if err := activation.check(); err != nil {
			return err
		}
		if err := profile.check(); err != nil {
			return err
		}
		current, err := liveUpdate(store, alias)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, update) {
			return errLiveChanged
		}
		return nil
	})
	if errors.Is(err, errLiveChanged) {
		return nil // whoever changed it owns it now
	}
	return err
}
