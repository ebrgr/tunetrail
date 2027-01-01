package images

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestSubsonicProbeIdentifiesTuneTrail exercises a server that rejects Go's default client.
func TestSubsonicProbeIdentifiesTuneTrail(t *testing.T) {
	const userAgent = "TuneTrail/fixture ( https://github.com/ebrgr/tunetrail )"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != userAgent {
			http.Error(w, "identify your client", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok"}}`)
	}))
	defer srv.Close()
	if err := TestSubsonic(t.Context(), srv.URL, "apiKey=fixture-key", userAgent); err != nil {
		t.Fatal(err)
	}
}

// TestSubsonicProbe exercises success, redirect, status, response size and JSON validation.
func TestSubsonicProbe(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		redirect bool
		wantErr  bool
	}{
		{"ok", 200, `{"subsonic-response":{"status":"ok"}}`, false, false},
		{"remote error", 200, `{"subsonic-response":{"status":"failed"}}`, false, true},
		{"invalid JSON", 200, `not-json`, false, true},
		{"trailing JSON", 200, `{"subsonic-response":{"status":"ok"}} {}`, false, true},
		{"http error", 500, `error`, false, true},
		{"redirect", 302, "", true, true},
		{"oversized", 200, strings.Repeat("x", (8<<20)+1), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/base/rest/ping.view" || r.URL.Query().Get("u") != "test" || r.URL.Query().Get("v") != "1.13.0" {
					t.Errorf("invalid request path or parameters")
				}
				if tc.redirect {
					w.Header().Set("Location", "/other")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			err := TestSubsonic(context.Background(), srv.URL+"/base/", "u=test&p=value", "fixture-client")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v", err)
			}
		})
	}
	// #97: a malformed key is refused without repeating it.
	if err := TestSubsonic(context.Background(), "http://127.0.0.1:1", "apiKey=fictional-secret%zz", "fixture-client"); err == nil || strings.Contains(err.Error(), "fictional-secret") {
		t.Fatalf("malformed key: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := TestSubsonic(ctx, "http://127.0.0.1:1", "u=test&p=value", "fixture-client"); err == nil {
		t.Fatal("cancelled context accepted")
	}
}

// TestSubsonicProbeCancelsInFlight ensures cancellation interrupts an active response.
func TestSubsonicProbeCancelsInFlight(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- TestSubsonic(ctx, srv.URL, "u=test&p=value", "fixture-client") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled request succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request did not stop")
	}
}
