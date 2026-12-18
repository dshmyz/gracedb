package store

import (
	"sync"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestConcurrentUpsertAndSearch(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "seed", []float32{1, 0, 0}, "seed", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	const iterations = 50
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if _, err := s.Upsert("c", "", []float32{float32(i + 1), 1, 0}, "x", nil, nil); err != nil {
				t.Errorf("upsert: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
				TopK:            5,
				UseVectorSearch: true,
			}); err != nil {
				t.Errorf("search: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}

func TestConcurrentUpsertAndSaveIndex(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "seed", []float32{1, 0, 0}, "seed", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	const iterations = 30
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if _, err := s.Upsert("c", "", []float32{float32(i + 1), 1, 0}, "x", nil, nil); err != nil {
				t.Errorf("upsert: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if err := s.SaveIndex("c"); err != nil {
				t.Errorf("save index: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}
