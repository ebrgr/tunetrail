package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
)

var errRelayRuntimeMissing = errors.New("relay runtime is not configured")

// RelayRuntime supplies external operations without coupling persistence to their implementations.
// ConfigureRelayRuntime publishes an immutable copy before any relay claim or resume.
type RelayRuntime struct {
	Probe func(ctx context.Context, p relaypolicy.NetworkPolicy, url, token string) error
	Log   func(ctx context.Context, profile int32, d relaypolicy.Diagnostic, now time.Time)
	// AllowHTTP and AllowPrivate are the relay network policy of the server configuration (#158).
	// A store without a runtime allows neither.
	AllowHTTP, AllowPrivate bool
}

// relayNetworkFlags returns the startup relay network policy that the engine configured.
func (s *Sqlite) relayNetworkFlags() (allowHTTP, allowPrivate bool) {
	runtime := s.relayRuntime.Load()
	if runtime == nil {
		return false, false
	}
	return runtime.AllowHTTP, runtime.AllowPrivate
}

// ConfigureRelayRuntime publishes complete relay operations once for this store's lifetime.
func (s *Sqlite) ConfigureRelayRuntime(runtime RelayRuntime) error {
	if runtime.Probe == nil || runtime.Log == nil {
		return fmt.Errorf("relay runtime: %w", db.ErrInvalidInput)
	}
	if !s.relayRuntime.CompareAndSwap(nil, &runtime) {
		return fmt.Errorf("relay runtime already configured: %w", db.ErrConflict)
	}
	return nil
}
