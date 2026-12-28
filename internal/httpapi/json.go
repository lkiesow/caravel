package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
)

// maxJSONBodyBytes limits the body of every JSON request. The largest text the
// app limits itself is a 64 KiB note, so this leaves plenty of room even for a
// batch of locations. Uploads are multipart and set their own, larger limits.
const maxJSONBodyBytes = 1 << 20

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeErrorCode adds a stable machine-readable "code" alongside the human
// message, for the cases where the client must react differently to two
// failures that share a status. The message stays for logs and for anything
// that has no specific handling; the code is what a UI branches on, so it must
// not be reworded the way a message freely can be.
func writeErrorCode(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

// readJSON decodes the request body into v, reading at most maxJSONBodyBytes.
// Answer its error with writeBodyError.
func readJSON(r *http.Request, v any) error {
	// No ResponseWriter for MaxBytesReader: it would only use it to have the
	// connection closed, which it cannot do through the middleware's wrappers.
	// net/http reads no more than 256 KiB of what is left before it gives up on
	// the connection by itself.
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxJSONBodyBytes))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// writeBodyError answers a request whose body could not be used. A body that
// was too large or too slow gets the status for that; anything else, including
// a nil err from a handler that also checks a required field, is a 400 with
// message.
func writeBodyError(w http.ResponseWriter, err error, message string) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	case errors.Is(err, os.ErrDeadlineExceeded):
		writeError(w, http.StatusRequestTimeout, "request body took too long to arrive")
	default:
		writeError(w, http.StatusBadRequest, message)
	}
}
