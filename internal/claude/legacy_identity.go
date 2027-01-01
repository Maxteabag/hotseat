package claude

import (
	"bytes"
	"os"
	"path/filepath"
)

// Older saved accounts can lack oauthAccount.json. Only after both the
// credential and current-profile writes have succeeded may Claude itself
// supply the missing identity. An interrupted switch writes just the alias.
// A NUL cannot occur in a directory name, so those markers never qualify.
const awaitingIdentity = "\x00identity:"

func legacyConfirmed(store ProfileStore) bool {
	root := store.ProfilesDir()
	pending, err := os.ReadFile(filepath.Join(root, ".switching"))
	if err != nil || !bytes.HasPrefix(pending, []byte(awaitingIdentity)) {
		return false
	}
	alias := string(pending[len(awaitingIdentity):])
	if alias == "" || alias == "." || alias == ".." || filepath.Base(alias) != alias {
		return false
	}
	active, err := os.ReadFile(filepath.Join(root, ".current_profile"))
	if err != nil || string(active) != alias {
		return false
	}
	meta, err := ReadJSON(filepath.Join(root, alias, "meta.json"))
	if err != nil {
		return false
	}
	config, err := ReadJSON(IdentityFile(store.Root()))
	if err != nil {
		return false
	}
	identity := getMap(config, "oauthAccount")
	email, org := getString(meta, "email"), getString(meta, "orgUuid")
	return email != "" && org != "" && email == getString(identity, "emailAddress") && org == getString(identity, "organizationUuid")
}
