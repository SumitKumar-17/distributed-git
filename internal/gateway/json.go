package gateway

import (
	"encoding/json"
	"io"
)

func writeDecisions(w io.Writer, d []Decision, inflight, rejected int64) {
	if d == nil {
		d = []Decision{}
	}
	json.NewEncoder(w).Encode(map[string]any{"recent": d, "inflight": inflight, "rejected_overload": rejected})
}
