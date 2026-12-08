package http

import (
	"log/slog"
	"net/http"
)

// internalError logs err with the request it happened on and sends the client
// a generic 500. Internal errors (database, filesystem) can reveal paths,
// schema and other details, so they are never sent to clients.
func internalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
