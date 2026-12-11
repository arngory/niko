package libcore

import (
	"io"

	"libcore/nikoredact"
)

// SetLogRedactions sets the literal strings left out of the log from now on (the user's node hosts), one per line
// (nikoredact.SetLiterals).
func SetLogRedactions(list string) { nikoredact.SetLiterals(list) }

// RedactLog is text without secrets and the registered literals, for the log and the debug export (nikoredact.Log).
func RedactLog(text string) string { return nikoredact.Log(text) }

// redactingWriter redacts what passes to w.
type redactingWriter struct{ w io.Writer }

func (r redactingWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write([]byte(RedactLog(string(p)))); err != nil {
		return 0, err
	}
	return len(p), nil
}
