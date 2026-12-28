package reconciliation

import (
	"strings"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

// Origin normalizes display of older manifests too, leaving their bytes and import digest intact.
func (e Entry) Origin() string { return ingest.ListenOrigin(e.Item.Snapshot) }

// Sender distinguishes the uploader from the listening service when both were declared.
func (e Entry) Sender() string {
	sender := strings.TrimSpace(e.Item.Snapshot.SubmissionClient)
	if strings.EqualFold(ingest.CanonicalOrigin(sender), e.Origin()) {
		return ""
	}
	return sender
}
