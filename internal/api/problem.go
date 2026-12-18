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

// newProblem builds a problem; slug names its type, for example "insufficient-funds".
func newProblem(status int, slug, title, detail string) Problem {
	return Problem{Type: problemBase + slug, Title: title, Status: status, Detail: detail}
}

func sendProblem(w http.ResponseWriter, p Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	json.NewEncoder(w).Encode(p)
}

func writeProblem(w http.ResponseWriter, status int, slug, title, detail string) {
	sendProblem(w, newProblem(status, slug, title, detail))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
