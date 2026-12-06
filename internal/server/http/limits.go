package http

import (
	"errors"
	"net/http"
	"time"
)

// Request body limits. Bodies past these sizes are refused with 413 instead
// of being read into memory.
const (
	// DefaultMaxJSONBytes caps small JSON bodies (register, create vault).
	DefaultMaxJSONBytes int64 = 64 << 10 // 64 KiB
	// DefaultMaxManifestBytes caps a manifest upload. Each file adds about
	// 200 bytes before encryption and base64, so this fits well over 100,000 files.
	DefaultMaxManifestBytes int64 = 32 << 20 // 32 MiB
	// DefaultMaxBlobBytes caps one encrypted file. PutBlob holds the body in
	// memory to check its hash, so this also bounds memory per upload.
	DefaultMaxBlobBytes int64 = 256 << 20 // 256 MiB
)

// Server timeouts. Read and write timeouts are generous enough to move a
// DefaultMaxBlobBytes blob over a slow (~1 MB/s) connection; the header
// timeout is what stops slow-loris style connections from piling up.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 5 * time.Minute
	writeTimeout      = 5 * time.Minute
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10 // 64 KiB
)

// NewServer returns an http.Server for addr with timeouts and a header size
// limit set. The standard library's defaults have no timeouts at all.
func NewServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

func (h *Handler) maxJSON() int64     { return orDefault(h.maxJSONBytes, DefaultMaxJSONBytes) }
func (h *Handler) maxManifest() int64 { return orDefault(h.maxManifestBytes, DefaultMaxManifestBytes) }
func (h *Handler) maxBlob() int64     { return orDefault(h.maxBlobBytes, DefaultMaxBlobBytes) }

func orDefault(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

// limitBody caps r.Body at n bytes. It answers 413 straight away when the
// declared Content-Length is already too large, and returns false.
func limitBody(w http.ResponseWriter, r *http.Request, n int64) bool {
	if r.ContentLength > n {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, n)
	return true
}

// isTooLarge reports whether err came from reading past a limitBody cap.
func isTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
