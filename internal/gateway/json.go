package gateway

import (
	"encoding/json"
	"io"
)

func writeDecisions(w io.Writer, d []Decision) {
	if d == nil {
		d = []Decision{}
	}
	json.NewEncoder(w).Encode(map[string]any{"recent": d})
}
