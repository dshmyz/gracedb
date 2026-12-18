package store

import (
	"strings"
	"sync"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

type recordingKV struct {
	KVBackend
	mu         sync.Mutex
	iterStarts []string
}

func (r *recordingKV) Update(fn func(tx KVTxn) error) error {
	return r.KVBackend.Update(func(tx KVTxn) error {
		return fn(&recordingTxn{KVTxn: tx, rec: r})
	})
}

func (r *recordingKV) View(fn func(tx KVTxn) error) error {
	return r.KVBackend.View(func(tx KVTxn) error {
		return fn(&recordingTxn{KVTxn: tx, rec: r})
	})
}

func (r *recordingKV) reset() {
	r.mu.Lock()
	r.iterStarts = nil
	r.mu.Unlock()
}

func (r *recordingKV) sawPrefix(prefix string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, start := range r.iterStarts {
		if strings.HasPrefix(start, prefix) {
			return true
		}
	}
	return false
}

type recordingTxn struct {
	KVTxn
	rec *recordingKV
}

func (t *recordingTxn) NewIterator(start []byte) KVIterator {
	t.rec.mu.Lock()
	t.rec.iterStarts = append(t.rec.iterStarts, string(start))
	t.rec.mu.Unlock()
	return t.KVTxn.NewIterator(start)
}

func TestKnowledgeMutationsDoNotScanFTSKeyspaces(t *testing.T) {
	rec := &recordingKV{KVBackend: NewMemKV()}
	s, err := NewWithKV(types.DefaultConfig(), rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	rec1, err := s.SaveKnowledge("docs", "k1", "Title", "zebra", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	chunkID := rec1.ChunkIDs[0]

	if err := s.Update(func(tx KVTxn) error {
		if err := tx.Set([]byte(ftsPrefix+"zebra:"+coll.ID+":k1:"+chunkID), nil); err != nil {
			return err
		}
		if err := tx.Set([]byte("fts:keep:"+coll.ID+":embedding-1"), nil); err != nil {
			return err
		}
		if err := tx.Set([]byte("know:fts:keep:"+coll.ID+":k2:chunk-2"), nil); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	newContent := "pineapple"
	ops := []struct {
		name string
		run  func() error
	}{
		{
			name: "update",
			run: func() error {
				_, err := s.UpdateKnowledge("docs", "k1", types.KnowledgeUpdateRequest{Content: &newContent})
				return err
			},
		},
		{
			name: "save",
			run: func() error {
				_, err := s.SaveKnowledge("docs", "k1", "Title", "updated", types.KnowledgeSaveRequest{})
				return err
			},
		},
		{
			name: "delete",
			run: func() error {
				return s.DeleteKnowledge("docs", "k1")
			},
		},
	}
	for _, op := range ops {
		rec.reset()
		if err := op.run(); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if rec.sawPrefix(ftsPrefix) {
			t.Fatalf("%s scanned the shared fts: namespace", op.name)
		}
		if rec.sawPrefix(knowFTSPrefix) {
			t.Fatalf("%s scanned the knowledge FTS namespace", op.name)
		}
	}

	if err := s.View(func(tx KVTxn) error {
		for _, key := range []string{
			"fts:keep:" + coll.ID + ":embedding-1",
			"know:fts:keep:" + coll.ID + ":k2:chunk-2",
		} {
			if _, err := tx.Get([]byte(key)); err != nil {
				return &missingKeyError{key: key, err: err}
			}
		}
		if _, err := tx.Get([]byte(ftsPrefix + "zebra:" + coll.ID + ":k1:" + chunkID)); err == nil {
			return &missingKeyError{key: "legacy zebra key still present", err: nil}
		} else if err != ErrKVNotFound {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type missingKeyError struct {
	key string
	err error
}

func (e *missingKeyError) Error() string {
	if e.err != nil {
		return "missing key " + e.key + ": " + e.err.Error()
	}
	return e.key
}
