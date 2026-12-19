package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

type unavailableHistory338 struct{}

// ListenBrainzHistory simulates a storage failure after profile authorization.
func (unavailableHistory338) ListenBrainzHistory(context.Context, *int64, *int64, int) (*db.ListenBrainzHistory, error) {
	return nil, errors.New("private storage details")
}

// TestListenBrainz338Unavailable keeps database details out of the public error envelope.
func TestListenBrainz338Unavailable(t *testing.T) {
	w := httptest.NewRecorder()
	LbzListensHandler(unavailableHistory338{})(w, httptest.NewRequest("GET", "/", nil))
	require.Equal(t, 503, w.Code)
	require.JSONEq(t, `{"code":503,"error":"Cannot fetch user listens right now."}`, w.Body.String())
}
