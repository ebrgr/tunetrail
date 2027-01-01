package relayoutbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/stretchr/testify/require"
)

type fixtureStore struct {
	Store
	base              string
	outcomes          map[string]relay.Class
	releases, missing int
}

func (s *fixtureStore) RelayTarget(context.Context, relay.Batch) (string, string, relay.NetworkPolicy, error) {
	host := strings.TrimPrefix(s.base, "http://")
	return s.base, "fictional-token", relay.NetworkPolicy{Permissions: relay.Permissions{
		{HostPort: host, HTTP: true},
		{HostPort: host, Private: true, Prefix: netip.MustParsePrefix("127.0.0.1/32")},
	}}, nil
}

func (*fixtureStore) RelayPayload(_ context.Context, _ relay.Batch, item relay.Item) ([]byte, error) {
	if item.ID == "deleted" {
		return nil, db.ErrNotFound
	}
	return []byte(`{"track_metadata":{"track_name":"` + item.ID + `"}}`), nil
}

func (s *fixtureStore) FailRelaySource(context.Context, relay.Batch, relay.Item, error) error {
	s.missing++
	return nil
}
func (*fixtureStore) RenewRelayBatch(context.Context, relay.Batch, time.Time, ...relay.Item) (bool, error) {
	return true, nil
}
func (s *fixtureStore) FinishRelayBatch(ctx context.Context, _ relay.Batch, items []relay.Item, result relay.Result, _ time.Time, release bool) (bool, error) {
	if err := ctx.Err(); err != nil && !release {
		return false, err
	}
	if release {
		s.releases++
	}
	if result.Class == relay.Success || (result.Class == relay.BadRequest && len(items) == 1) {
		for _, item := range items {
			s.outcomes[item.ID] = result.Class
		}
	}
	return true, nil
}

// TestWorkerBisectsAndSettles isolates one rejected item and still delivers the valid items.
func TestWorkerBisectsAndSettles(t *testing.T) {
	calls := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch struct {
			Type    string            `json:"listen_type"`
			Payload []json.RawMessage `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			w.WriteHeader(500)
			return
		}
		if got := r.UserAgent(); got != "fixture-agent" {
			t.Errorf("delivery User-Agent = %q", got)
		}
		calls <- batch.Type
		for _, item := range batch.Payload {
			if strings.Contains(string(item), `"bad"`) {
				w.WriteHeader(400)
				return
			}
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	store := &fixtureStore{base: server.URL, outcomes: map[string]relay.Class{}}
	process(t.Context(), store, "fixture-agent", relay.Batch{PostBudget: 6, Items: []relay.Item{{ID: "a"}, {ID: "bad"}, {ID: "b"}, {ID: "deleted"}}}, time.Now)
	require.Equal(t, map[string]relay.Class{"a": relay.Success, "bad": relay.BadRequest, "b": relay.Success}, store.outcomes)
	require.Equal(t, 1, store.missing)
	require.Equal(t, 1, store.releases)
	require.Len(t, calls, 5)
	require.Equal(t, "import", <-calls)
}

// TestWorkerCancellation releases the claim without settling the canceled request as a failure.
func TestWorkerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(503)
	}))
	defer server.Close()
	store := &fixtureStore{base: server.URL, outcomes: map[string]relay.Class{}}
	process(ctx, store, "fixture-agent", relay.Batch{PostBudget: 2, Items: []relay.Item{{ID: "a"}}}, time.Now)
	require.Empty(t, store.outcomes)
	require.Equal(t, 1, store.releases)
}

// queueStore is a scripted queue: items become claimable at due, until a claim takes them.
type queueStore struct {
	fixtureStore
	wake                       chan struct{}
	mu                         sync.Mutex
	due                        time.Time // zero means nothing is scheduled
	configured                 bool
	nextErr, claimErr, target  error
	looks, claims, configFails int
	delivered                  []time.Time
}

func newQueueStore() *queueStore {
	return &queueStore{wake: make(chan struct{}, 1), configured: true}
}

// raise mirrors the commit hook of the real store.
func (s *queueStore) raise() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// enqueue changes the script the way a commit does: state first, then the wake.
func (s *queueStore) enqueue(change func()) {
	s.mu.Lock()
	change()
	s.mu.Unlock()
	s.raise()
}

func (s *queueStore) RelayWake() <-chan struct{} { return s.wake }

func (s *queueStore) NextRelayWork(context.Context) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.looks++
	if !s.configured {
		return time.Time{}, s.nextErr
	}
	return s.due, s.nextErr
}

func (s *queueStore) ClaimRelayBatch(context.Context, time.Time) (relay.Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims++
	if s.claimErr != nil {
		return relay.Batch{}, s.claimErr
	}
	if s.due.IsZero() || s.due.After(time.Now()) {
		return relay.Batch{}, nil
	}
	s.raise() // A real claim commits.
	if s.target == nil {
		s.due = time.Time{}
		s.delivered = append(s.delivered, time.Now())
	}
	return relay.Batch{Items: []relay.Item{{ID: "deleted"}}, PostBudget: 1}, nil
}

func (s *queueStore) RelayTarget(context.Context, relay.Batch) (string, string, relay.NetworkPolicy, error) {
	return "", "", relay.NetworkPolicy{}, s.target
}

func (s *queueStore) FailRelaySource(context.Context, relay.Batch, relay.Item, error) error {
	return nil
}

func (s *queueStore) FinishRelayBatch(_ context.Context, _ relay.Batch, _ []relay.Item, result relay.Result, _ time.Time, _ bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if result.Class == relay.ConfigInvalid {
		s.configFails++
	}
	s.raise() // Releasing the claim commits too.
	return true, nil
}

// counts returns the looks, claims and deliveries so far.
func (s *queueStore) counts() (int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.looks, s.claims, len(s.delivered)
}

// startWork runs one worker on the fake clock and stops it when the test ends.
func startWork(t *testing.T, store Store) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); work(ctx, ctx, store, "fixture-agent", time.Now) }()
	t.Cleanup(func() { cancel(); <-done })
}

// TestIdleWorkerDoesNotPoll bounds the looks of an idle worker to one per minute, and requires that
// nothing is claimed while no destination or item exists (ISSUE-400).
func TestIdleWorkerDoesNotPoll(t *testing.T) {
	for _, configured := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			store := newQueueStore()
			store.configured = configured
			startWork(t, store)
			time.Sleep(10*time.Minute + time.Second)
			looks, claims, _ := store.counts()
			require.LessOrEqual(t, looks, 11)
			require.Zero(t, claims)
		})
	}
}

// TestWorkerWakes requires new work, and work found by turning a relay on, to start at once.
func TestWorkerWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newQueueStore()
		store.configured = false
		startWork(t, store)
		time.Sleep(10 * time.Second)
		store.enqueue(func() { store.due = time.Now() })
		time.Sleep(10 * time.Second)
		_, claims, _ := store.counts()
		require.Zero(t, claims, "no destination, no claim")
		store.enqueue(func() { store.configured = true })
		synctest.Wait()
		_, _, delivered := store.counts()
		require.Equal(t, 1, delivered)
		time.Sleep(10 * time.Second)
		store.enqueue(func() { store.due = time.Now() })
		synctest.Wait()
		_, _, delivered = store.counts()
		require.Equal(t, 2, delivered)
	})
}

// TestWorkerRunsDueRetryOnTime requires a later retry to start at its time without any wake, also
// when it is further away than one capped wait.
func TestWorkerRunsDueRetryOnTime(t *testing.T) {
	for _, delay := range []time.Duration{3 * time.Second, 150 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			store := newQueueStore()
			due := time.Now().Add(delay)
			store.due = due
			startWork(t, store)
			time.Sleep(delay + time.Second)
			store.mu.Lock()
			defer store.mu.Unlock()
			require.Equal(t, []time.Time{due}, store.delivered)
			require.Equal(t, 1, store.claims)
		})
	}
}

// TestWorkerPacesFailedClaims requires failures to be retried soon but never in a loop, although
// every claim raises a wake of its own.
func TestWorkerPacesFailedClaims(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		nextErr, claimErr, target error
	}{
		{"busy look", errors.New("SQLITE_BUSY"), nil, nil},
		{"busy claim", nil, errors.New("SQLITE_BUSY"), nil},
		{"target read", nil, nil, errors.New("target lookup failed")},
		{"invalid config", nil, nil, relay.ErrConfigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := newQueueStore()
				store.due, store.nextErr, store.claimErr, store.target = time.Now(), tc.nextErr, tc.claimErr, tc.target
				startWork(t, store)
				time.Sleep(5*time.Second + time.Millisecond)
				looks, claims, delivered := store.counts()
				require.Equal(t, 6, looks)
				require.Zero(t, delivered)
				if tc.nextErr == nil {
					require.Equal(t, 6, claims)
				}
				store.mu.Lock()
				require.Equal(t, errors.Is(tc.target, relay.ErrConfigInvalid), store.configFails > 0)
				// Once the failure ends the work goes on without a new wake.
				store.nextErr, store.claimErr, store.target = nil, nil, nil
				store.mu.Unlock()
				time.Sleep(time.Second)
				_, _, delivered = store.counts()
				require.Equal(t, 1, delivered)
			})
		})
	}
}

// A successful response remains settled when shutdown cancels the request context.
func TestWorkerSettlesSuccessAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	store := &fixtureStore{outcomes: map[string]relay.Class{}}
	items := []relay.Item{{ID: "accepted"}}
	ok, err := finishAttempt(ctx, store, relay.Batch{}, items, relay.Result{Class: relay.Success}, time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, relay.Success, store.outcomes["accepted"])
}
