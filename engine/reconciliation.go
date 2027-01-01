package engine

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
)

// startReconciliation attaches durable local import admission to the server's worker lifecycle.
// The administration page raises wake when it saves confirmed work (#156).
func startReconciliation(ctx context.Context, store any, wake chan struct{}) <-chan struct{} {
	s, ok := store.(reconciliation.Store)
	if !ok {
		done := make(chan struct{})
		close(done)
		return done
	}
	return (reconciliation.Manager{Root: cfg.ConfigDir(), Store: s, Wake: wake}).Run(ctx)
}
