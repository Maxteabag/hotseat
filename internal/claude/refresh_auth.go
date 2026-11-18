package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// ErrReauthenticationRequired is emitted only when the official CLI removes the
// isolated stored grant and reports a terminal, structured authentication failure.
// A generic process failure, quota error or authentication-looking text is not it.
var ErrReauthenticationRequired = errors.New("native CLI removed the saved login and requires authentication")

const refreshEvidenceLimit = 64 * 1024

// An unlinked descriptor captures output without a pathname, a pipe waiter, or
// persisted diagnostic logs. If this OS refuses unlinking an open file, leave
// diagnostics unavailable rather than change the refresh or guess authentication.
func refreshEvidenceFile(work string) *os.File {
	f, err := os.CreateTemp(work, "native-auth-proof-")
	if err != nil {
		return nil
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil
	}
	return f
}

func nativeRefreshRejectedLogin(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > refreshEvidenceLimit {
		return false
	}
	data := make([]byte, info.Size())
	if _, err = f.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	rejected, terminal, succeeded := false, false, false
	for _, raw := range bytes.Split(data, []byte("\n")) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var event struct {
			Type    string `json:"type"`
			Error   string `json:"error"`
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
			IsError bool `json:"is_error"`
		}
		if json.Unmarshal(raw, &event) != nil {
			return false
		}
		if event.Type == "assistant" && event.Message.Role == "assistant" && event.Error == "authentication_failed" {
			rejected = true
		}
		if event.Type == "result" {
			terminal = event.IsError
			if !event.IsError {
				succeeded = true
			}
		}
	}
	return rejected && terminal && !succeeded
}
