package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// Benchmarks for FTS index persistence: how long a full rebuild of the lexical
// index takes at different corpus sizes, for both generic collections
// (RebuildFTSIndex) and memory buckets (RebuildMemoryFTSIndex).

const benchDocs = "the quick brown fox jumps over the lazy dog and the cat sleeps quietly"

// seedCollectionFTS inserts n embeddings and their FTS entries into a collection.
func seedCollectionFTS(b *testing.B, n int) (*BadgerStore, string) {
	b.Helper()
	b.StopTimer()
	s := benchStore(b)
	b.Cleanup(func() { s.Close() })
	coll, _ := s.CreateCollection("bench")
	for i := 0; i < n; i++ {
		embID, err := s.Upsert("bench", "doc", []float32{0.1}, benchDocs, nil, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := s.IndexFTS(coll.ID, embID, benchDocs); err != nil {
			b.Fatal(err)
		}
	}
	b.StartTimer()
	return s, coll.ID
}

func BenchmarkRebuildFTSIndex100(b *testing.B) {
	benchmarkRebuildFTSIndex(b, 100)
}

func BenchmarkRebuildFTSIndex1000(b *testing.B) {
	benchmarkRebuildFTSIndex(b, 1000)
}

func BenchmarkRebuildFTSIndex5000(b *testing.B) {
	benchmarkRebuildFTSIndex(b, 5000)
}

func benchmarkRebuildFTSIndex(b *testing.B, n int) {
	// Under -short, drop the largest corpus so `go test -short -bench=.` stays
	// fast while still exercising the rebuild path at realistic sizes.
	if testing.Short() && n == 5000 {
		b.Skip("skip 5000-doc rebuild under -short")
	}
	s, _ := seedCollectionFTS(b, n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.RebuildFTSIndex("bench"); err != nil {
			b.Fatal(err)
		}
	}
}

// seedMemoryFTS saves n memories into one user/namespace bucket.
func seedMemoryFTS(b *testing.B, n int) (*BadgerStore, string) {
	b.Helper()
	b.StopTimer()
	s := benchStore(b)
	b.Cleanup(func() { s.Close() })
	for i := 0; i < n; i++ {
		if _, err := s.SaveMemory(types.MemorySaveRequest{
			UserID: "u", Namespace: "notes", Content: benchDocs,
		}); err != nil {
			b.Fatal(err)
		}
	}
	bucketID := "memory:user:u:notes"
	b.StartTimer()
	return s, bucketID
}

func BenchmarkRebuildMemoryFTSIndex100(b *testing.B) {
	benchmarkRebuildMemoryFTSIndex(b, 100)
}

func BenchmarkRebuildMemoryFTSIndex1000(b *testing.B) {
	benchmarkRebuildMemoryFTSIndex(b, 1000)
}

func BenchmarkRebuildMemoryFTSIndex5000(b *testing.B) {
	benchmarkRebuildMemoryFTSIndex(b, 5000)
}

func benchmarkRebuildMemoryFTSIndex(b *testing.B, n int) {
	// Under -short, drop the largest bucket so `go test -short -bench=.` stays
	// fast while still exercising the rebuild path at realistic sizes.
	if testing.Short() && n == 5000 {
		b.Skip("skip 5000-memory rebuild under -short")
	}
	s, bucketID := seedMemoryFTS(b, n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.RebuildMemoryFTSIndex(bucketID); err != nil {
			b.Fatal(err)
		}
	}
}
