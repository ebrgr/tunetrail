package db

import (
	"errors"
	"fmt"
)

// ErrNotFound is returned by Store methods when a queried row does not exist.
var ErrNotFound = errors.New("not found")

// ErrInvalidInput marks identities or values rejected before mutation.
var ErrInvalidInput = errors.New("invalid input")

// ErrConflict marks a stale credential or confirmation snapshot.
var ErrConflict = errors.New("data changed")

// ErrAlbumMergeLinkedReceipts marks a source album whose linked listens prevent reassignment.
var ErrAlbumMergeLinkedReceipts = errors.New("source album has listens linked to receipts")

// ErrIdentityTaken is the conflict of a username or profile address that another account uses (ISSUE-269).
var ErrIdentityTaken = fmt.Errorf("profile identity: %w", ErrConflict)

// ErrUncertainAlbum marks tied candidates or conflicting release evidence.
var ErrUncertainAlbum = errors.New("uncertain album identity")

// ErrAmbiguousTrack marks multiple tracks matching the supplied alias and credits.
var ErrAmbiguousTrack = errors.New("ambiguous track identity")

// ErrCatalogChanged reports that an OnlyIfAbsent save found the entry already in the catalog,
// created by another writer after the caller's lookup. Nothing was written; look it up again (#102).
var ErrCatalogChanged = errors.New("catalog changed since the lookup")

// ErrTrackIdentityConflict marks incompatible recording IDs for a matched track.
var ErrTrackIdentityConflict = errors.New("conflicting track identity")

// ErrUncertainPlayback marks a playing-now notice whose listen the history would leave pending (#152).
var ErrUncertainPlayback = errors.New("uncertain playback identity")

// ErrLastAdmin prevents removal of the last administrator and its profile.
var ErrLastAdmin = errors.New("last administrator is required")

// ErrForbidden marks an operation denied by the store's live authorization check.
var ErrForbidden = errors.New("operation forbidden")

// ErrRuleLimit refuses another metadata rule in a profile that already has the maximum (ISSUE-193).
var ErrRuleLimit = fmt.Errorf("%w: metadata rule limit reached", ErrInvalidInput)
