package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

type issue256Store struct {
	submitListenHandlerStore
	db.ProfileStore
	url      string
	approved bool
	policy   relay.NetworkPolicy
	deadline chan time.Duration
}

func (s *issue256Store) GetProfileRelay(context.Context, int32) (string, string, error) {
	return s.url, "secret", nil
}
func (s *issue256Store) NowPlayingRelayTarget(ctx context.Context, _ int32) (string, string, relay.NetworkPolicy, error) {
	if s.deadline != nil {
		deadline, ok := ctx.Deadline()
		if !ok {
			s.deadline <- 0
		} else {
			s.deadline <- time.Until(deadline)
		}
	}
	if !s.approved {
		return "", "", relay.NetworkPolicy{}, db.ErrNotFound
	}
	return s.url, "secret", s.policy, nil
}

// requireIdleNowPlaying waits for the background attempts of earlier submissions to free every slot, which
// the whole package shares: a notice sent while they are busy is dropped by design.
func requireIdleNowPlaying(t *testing.T) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	held := 0
	defer func() {
		for range held {
			<-nowPlayingRelaySlots
		}
	}()
	for held < cap(nowPlayingRelaySlots) {
		select {
		case nowPlayingRelaySlots <- struct{}{}:
			held++
		case <-deadline:
			t.Fatal("earlier relay attempts did not finish")
		}
	}
}

// TestRejectsDraftAndUnpermittedLoopback verifies the best-effort now-playing relay contract.
func TestRejectsDraftAndUnpermittedLoopback(t *testing.T) {
	requireIdleNowPlaying(t)
	for _, tc := range []struct {
		name     string
		approved bool
	}{{"draft", false}, {"network policy", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(http.StatusOK) }))
			defer server.Close()
			store := &issue256Store{url: server.URL, approved: tc.approved}
			log := zerolog.New(io.Discard)
			relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte(`{}`), &log)
			time.Sleep(200 * time.Millisecond)
			if hits.Load() != 0 {
				t.Fatalf("unexpected delivery: %d", hits.Load())
			}
		})
	}
}

// TestAllowedRelayDoesNotFollowRedirect verifies scoped permissions and one attempt.
func TestAllowedRelayDoesNotFollowRedirect(t *testing.T) {
	requireIdleNowPlaying(t)
	var requests atomic.Int32
	done := make(chan struct{}, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/submit-listens" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		done <- struct{}{}
		http.Redirect(w, r, "/redirected", http.StatusFound)
	}))
	defer destination.Close()
	host := strings.TrimPrefix(destination.URL, "http://")
	policy := relay.NetworkPolicy{Permissions: relay.Permissions{{HostPort: host, Prefix: netip.MustParsePrefix("127.0.0.1/32"), HTTP: true, Private: true}}}
	store := &issue256Store{url: destination.URL, approved: true, policy: policy}
	log := zerolog.New(io.Discard)
	relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte(`{}`), &log)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("delivery did not arrive")
	}
	time.Sleep(100 * time.Millisecond)
	if requests.Load() != 1 {
		t.Fatalf("got %d requests", requests.Load())
	}
}

// TestSaturatedNowPlayingRelayDoesNotBlockPlayer verifies that saturated slots do not block a player.
func TestSaturatedNowPlayingRelayDoesNotBlockPlayer(t *testing.T) {
	requireIdleNowPlaying(t)
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- struct{}{}; <-release }))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	store := &issue256Store{url: server.URL, approved: true, policy: relay.NetworkPolicy{Permissions: relay.Permissions{{HostPort: host, Prefix: netip.MustParsePrefix("127.0.0.1/32"), HTTP: true, Private: true}}}}
	log := zerolog.New(io.Discard)
	for range 4 {
		relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte(`{}`), &log)
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("attempt did not start")
		}
	}
	returned := make(chan struct{})
	go func() {
		relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte(`{}`), &log)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("submission blocked")
	}
	select {
	case <-entered:
		close(release)
		t.Fatal("saturated relay started another attempt")
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
}

// TestNowPlayingRelayFailureIsSanitizedAndNotRetried checks the best-effort failure path.
func TestNowPlayingRelayFailureIsSanitizedAndNotRetried(t *testing.T) {
	requireIdleNowPlaying(t)
	var requests atomic.Int32
	hit := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		hit <- struct{}{}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("sensitive response"))
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	store := &issue256Store{url: server.URL, approved: true, policy: relay.NetworkPolicy{Permissions: relay.Permissions{{HostPort: host, Prefix: netip.MustParsePrefix("127.0.0.1/32"), HTTP: true, Private: true}}}}
	output := make(issue256Log, 1)
	log := zerolog.New(output)
	relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte("sensitive payload"), &log)
	select {
	case <-hit:
	case <-time.After(time.Second):
		t.Fatal("attempt did not arrive")
	}
	var logged string
	select {
	case logged = <-output:
	case <-time.After(time.Second):
		t.Fatal("missing failure log")
	}
	if requests.Load() != 1 {
		t.Fatalf("got %d attempts", requests.Load())
	}
	for _, secret := range []string{"secret", server.URL, "sensitive"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log contains %q", secret)
		}
	}
	if !strings.Contains(logged, "relay submission failed") {
		t.Fatal("missing failure log")
	}
}

// TestRelayForwardsOriginalBody verifies the relay posts the exact
// submission bytes, including unknown metadata keys, without re-encoding.
func TestRelayForwardsOriginalBody(t *testing.T) {
	requireIdleNowPlaying(t)
	const body = `{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"A","track_name":"T","additional_info":{"custom_key":"keep-me"}}}]}`
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading relay body: %v", err)
		}
		received <- string(data)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	policy := relay.NetworkPolicy{Permissions: relay.Permissions{{HostPort: host, Prefix: netip.MustParsePrefix("127.0.0.1/32"), HTTP: true, Private: true}}}
	store := &issue256Store{url: server.URL, approved: true, policy: policy}
	log := zerolog.New(io.Discard)
	relayListenRequest(context.Background(), store, "fixture-agent", 1, []byte(body), &log)
	select {
	case got := <-received:
		require.Equal(t, body, got)
	case <-time.After(time.Second):
		t.Fatal("delivery did not arrive")
	}
}

// issue256Log synchronizes log capture with the background delivery.
type issue256Log chan string

func (c issue256Log) Write(p []byte) (int, error) { c <- string(p); return len(p), nil }

// TestNowPlayingRelayAttemptIncludesStoreInDeadline checks the deadline includes store access.
func TestNowPlayingRelayAttemptIncludesStoreInDeadline(t *testing.T) {
	requireIdleNowPlaying(t)
	deadlines := make(chan time.Duration, 1)
	store := &issue256Store{deadline: deadlines}
	log := zerolog.New(io.Discard)
	relayListenRequest(context.Background(), store, "fixture-agent", 1, nil, &log)
	select {
	case remaining := <-deadlines:
		if remaining <= 0 || remaining > 10*time.Second {
			t.Fatalf("invalid deadline: %s", remaining)
		}
	case <-time.After(time.Second):
		t.Fatal("target lookup did not start")
	}
}
