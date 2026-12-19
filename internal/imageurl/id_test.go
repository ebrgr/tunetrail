package imageurl

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// TestID099 keeps ID in step with the routes built by List.
func TestID099(t *testing.T) {
	id := uuid.New()
	if got := ID(List(context.Background(), &id)); got != id {
		t.Fatal(got)
	}
	if ID(List(context.Background(), nil)) != uuid.Nil || ID(models.ImageList{}) != uuid.Nil {
		t.Fatal("no image must give the nil ID")
	}
}
