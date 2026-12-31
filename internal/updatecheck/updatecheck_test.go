package updatecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestCheck covers newer, equal and older releases, and answers that must not be trusted.
func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name, body, current, want string
		status                    int
		fails                     bool
	}{
		{"newer", `{"tag_name":"v0.3.0","html_url":"https://example.invalid/"}`, "0.2.0", "0.3.0", 200, false},
		{"numeric order", `{"tag_name":"v0.10.0"}`, "0.9.0", "0.10.0", 200, false},
		{"equal", `{"tag_name":"v0.2.0"}`, "0.2.0", "", 200, false},
		{"older", `{"tag_name":"v0.9.0"}`, "0.10.0", "", 200, false},
		{"two-part current version", `{"tag_name":"v0.10.1"}`, "0.10", "0.10.1", 200, false},
		{"tag with a path", `{"tag_name":"v0.3.0/../../x"}`, "0.2.0", "", 200, true},
		{"pre-release tag", `{"tag_name":"v0.3.0-rc1"}`, "0.2.0", "", 200, true},
		{"not JSON", `<html>`, "0.2.0", "", 200, true},
		{"rate limited", `{}`, "0.2.0", "", 403, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("User-Agent"); got != "TuneTrail/"+tc.current {
					t.Errorf("User-Agent = %q", got)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			got, err := check(context.Background(), server.Client(), server.URL, tc.current)
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v", err)
			}
			if tc.want == "" {
				if got != nil {
					t.Fatalf("release = %+v", got)
				}
				return
			}
			if got == nil || got.Version != tc.want || got.URL != "https://github.com/ebrgr/tunetrail/releases/tag/v"+tc.want {
				t.Fatalf("release = %+v", got)
			}
		})
	}
}

// TestRun guards the stored answer, its survival after a failure and the shutdown during a request.
func TestRun(t *testing.T) {
	previous := &Release{Version: "9.0.0"}
	t.Cleanup(func() { available.Store(nil) })
	for _, tc := range []struct {
		name  string
		serve func(http.ResponseWriter, *http.Request)
		keeps bool
	}{
		{"newer release", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"v99999.0.0"}`)) }, false},
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, true},
		{"no answer", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			available.Store(previous)
			asked := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(asked)
				tc.serve(w, r)
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); run(ctx, server.Client(), server.URL) }()
			<-asked
			// Give an answer time to be stored, or wrongly discarded.
			for until := time.Now().Add(5 * time.Second); !tc.keeps && Available() == previous && time.Now().Before(until); {
				time.Sleep(time.Millisecond)
			}
			if tc.keeps {
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the check did not stop with its context")
			}
			if (Available() == previous) != tc.keeps {
				t.Fatalf("answer = %+v", Available())
			}
		})
	}
}
