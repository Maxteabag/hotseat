//go:build unix

package muse

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOverviewDoesNotWaitForAChildTheCLILeavesBehind(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "muse")
	script := "#!/bin/sh\nsleep 6 &\ncat <<'JSON'\n" + usageFixture + "\nJSON\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := &Muse{ConfigDir: writeAuth(t, authFixture), Binary: binary}
	started := time.Now()
	overview, err := m.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("waited %s for the CLI's background child", elapsed)
	}
	if overview.Account.Error != "" || len(overview.Account.Windows) == 0 {
		t.Fatalf("the complete answer was discarded: %+v", overview.Account)
	}
}
