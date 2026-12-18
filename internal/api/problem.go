package api

import (
	"encoding/json"
	"net/http"
)

// problemBase is where each problem type is documented (RFC 9457 asks for a URI).
const problemBase = "https://github.com/Kobi-Ampem/ledgr/blob/main/docs/errors.md#"

// Problem is an RFC 9457 problem details body.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// writeProblem sends a problem; slug names the problem type, for example "insufficient-funds".
func writeProblem(w http.ResponseWriter, status int, slug, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(Problem{Type: problemBase + slug, Title: title, Status: status,
		Detail: detail})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
