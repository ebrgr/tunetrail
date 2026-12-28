package engine

import (
	"net/http"
	"time"
)

const (
	// headerReadTimeout bounds the request line and headers only; a slow link sends them in well under a second.
	headerReadTimeout = 10 * time.Second
	// idleConnTimeout is longer than the usual keep-alive of a reverse proxy (one to two minutes), so the
	// proxy closes an idle connection first and never reuses one that this server has just closed.
	idleConnTimeout = 3 * time.Minute
)

// newHTTPServer builds the public server (#91). ReadTimeout and WriteTimeout stay unset on purpose:
// they cover the whole body and response, and would cut live streams, large imports and downloads.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: headerReadTimeout,
		IdleTimeout:       idleConnTimeout,
	}
}
