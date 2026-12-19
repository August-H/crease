package cli

import (
	"encoding/json"
	"io"
)

// Commands opting into JSON write exactly one value to stdout. Keep diagnostics
// on stderr so a failed command never looks like a successful empty result.
func writeJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(value)
}
