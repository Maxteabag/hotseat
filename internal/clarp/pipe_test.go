//go:build unix

package clarp

import (
	"os/exec"
	"testing"
	"time"
)

func TestRunDoesNotWaitForAChildTheCommandLeavesBehind(t *testing.T) {
	started := time.Now()
	out, err := (&Service{}).run(exec.Command("sh", "-c", "sleep 6 & echo '[]'"))
	if err != nil || string(out) != "[]\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("waited %s for the background child", elapsed)
	}
}
