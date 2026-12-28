package engine

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testLimit replaces the production limits, so each test ends in a fraction of a second.
const testLimit = 150 * time.Millisecond

// startLimitedServer serves the production configuration with only its two limits shortened.
func startLimitedServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := newHTTPServer("127.0.0.1:0", handler)
	require.Positive(t, server.ReadHeaderTimeout)
	require.Positive(t, server.IdleTimeout)
	server.ReadHeaderTimeout, server.IdleTimeout = testLimit, testLimit
	listener, err := net.Listen("tcp", server.Addr)
	require.NoError(t, err)
	go server.Serve(listener) //nolint:errcheck // it always returns ErrServerClosed after the cleanup
	t.Cleanup(func() { server.Close() })
	return listener.Addr().String()
}

// dialServer opens a raw connection that fails the test instead of blocking it.
func dialServer(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	return conn
}

// Whole-request limits would cut streams, imports and downloads, whatever their value.
func TestHTTPServerLimitsOnlyHeadersAndIdleConnections(t *testing.T) {
	server := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	require.Equal(t, headerReadTimeout, server.ReadHeaderTimeout)
	require.Equal(t, idleConnTimeout, server.IdleTimeout)
	require.Zero(t, server.ReadTimeout)
	require.Zero(t, server.WriteTimeout)
}

// The connection is closed although the client keeps sending header lines.
func TestHTTPServerClosesConnectionWithUnfinishedHeaders(t *testing.T) {
	addr := startLimitedServer(t, func(http.ResponseWriter, *http.Request) {
		t.Error("a request without complete headers reached the handler")
	})
	conn := dialServer(t, addr)
	_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n")
	require.NoError(t, err)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(testLimit / 5):
				if _, err := io.WriteString(conn, "X-Slow: 1\r\n"); err != nil {
					return
				}
			}
		}
	}()
	_, err = io.Copy(io.Discard, conn)
	// A close or a reset both mean that the server ended it; only the client deadline does not.
	require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the server kept the connection open")
}

// A kept-alive connection without a new request is released.
func TestHTTPServerClosesIdleConnection(t *testing.T) {
	conn := dialServer(t, startLimitedServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	require.NoError(t, err)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	_, err = reader.ReadByte()
	require.ErrorIs(t, err, io.EOF)
}

// The stream lasts several times both limits and arrives complete.
func TestHTTPServerKeepsLongStream(t *testing.T) {
	const events = 8
	addr := startLimitedServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range events {
			if _, err := io.WriteString(w, "data: tick\n\n"); err != nil {
				t.Errorf("stream interrupted: %v", err)
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("stream interrupted: %v", err)
				return
			}
			time.Sleep(testLimit / 2)
		}
	})
	started := time.Now()
	response, err := http.Get("http://" + addr)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, events, strings.Count(string(body), "data: tick"))
	require.Greater(t, time.Since(started), 2*testLimit)
}

// The upload pauses for longer than both limits between two parts of its body.
func TestHTTPServerKeepsLongUpload(t *testing.T) {
	received := make(chan string, 1)
	addr := startLimitedServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("upload interrupted: %v", err)
		}
		received <- string(body)
	})
	reader, writer := io.Pipe()
	go func() {
		for _, part := range []string{"first ", "second ", "third"} {
			io.WriteString(writer, part) //nolint:errcheck // a refused part fails the comparison below
			time.Sleep(2 * testLimit)
		}
		writer.Close()
	}()
	response, err := http.Post("http://"+addr, "application/octet-stream", reader)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "first second third", <-received)
}
