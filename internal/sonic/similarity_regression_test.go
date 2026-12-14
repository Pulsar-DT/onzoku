package sonic

import (
	"testing"

	"github.com/rapidfuge/onzoku/internal/db"
)

func TestFindPathClampsCountToCandidates(t *testing.T) {
	cands := []db.SonicEmbedding{
		{MediaFileID: "t1", Embedding: []float32{1, 0}},
		{MediaFileID: "t2", Embedding: []float32{0, 1}},
	}
	path := FindPath([]float32{1, 0}, []float32{0, 1}, cands, 1_000_000_000)
	if len(path) != 2 {
		t.Fatalf("FindPath len = %d, want 2", len(path))
	}
}
