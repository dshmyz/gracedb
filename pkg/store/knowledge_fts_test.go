package store

import (
	"strings"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func searchKnowledgeIDs(t *testing.T, s *BadgerStore, collection, query string) []string {
	t.Helper()
	resp, err := s.SearchKnowledge(collection, query, 10)
	if err != nil {
		t.Fatalf("SearchKnowledge(%q): %v", query, err)
	}
	ids := make([]string, 0, len(resp.Results))
	for _, r := range resp.Results {
		ids = append(ids, r.KnowledgeID)
	}
	return ids
}

func TestSaveKnowledge_ReplaceClearsOldChunksAndFTS(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}

	rec1, err := s.SaveKnowledge("docs", "k1", "Title", "zebra quantum", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec1.ChunkIDs) == 0 {
		t.Fatal("expected chunks after initial save")
	}
	if ids := searchKnowledgeIDs(t, s, "docs", "zebra"); len(ids) != 1 || ids[0] != "k1" {
		t.Fatalf("expected k1 for zebra before replace, got %v", ids)
	}

	rec2, err := s.SaveKnowledge("docs", "k1", "Title", "pineapple", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if ids := searchKnowledgeIDs(t, s, "docs", "zebra"); len(ids) != 0 {
		t.Fatalf("expected old term zebra to stop matching after replace, got %v", ids)
	}
	resp, err := s.SearchKnowledge("docs", "pineapple", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || resp.Results[0].KnowledgeID != "k1" {
		t.Fatalf("expected k1 for pineapple after replace, got %+v", resp.Results)
	}
	if !strings.Contains(resp.Results[0].Snippet, "pineapple") {
		t.Fatalf("expected snippet with matched chunk content, got %q", resp.Results[0].Snippet)
	}

	// Old chunks must be gone and only the new chunks remain.
	var storedChunkIDs []string
	err = s.View(func(tx KVTxn) error {
		prefix := []byte(knowChunkPrefix + coll.ID + ":k1:")
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			storedChunkIDs = append(storedChunkIDs, string(it.Key()[len(prefix):]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(storedChunkIDs) != len(rec2.ChunkIDs) {
		t.Fatalf("expected %d chunk keys after replace, got %v", len(rec2.ChunkIDs), storedChunkIDs)
	}
	for _, id := range rec1.ChunkIDs {
		for _, kept := range storedChunkIDs {
			if id == kept {
				t.Fatalf("old chunk %s still stored after replace", id)
			}
		}
	}

	// Knowledge FTS must not live in the shared collection fts: namespace.
	var sharedKeys []string
	err = s.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(ftsPrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			if strings.Contains(string(it.Key()), ":"+coll.ID+":k1:") {
				sharedKeys = append(sharedKeys, string(it.Key()))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sharedKeys) != 0 {
		t.Fatalf("expected knowledge FTS keys isolated from collection fts:, got %v", sharedKeys)
	}
	if ids, err := s.SearchFTS(coll.ID, "pineapple"); err != nil || len(ids) != 0 {
		t.Fatalf("collection FTS must not match knowledge chunks, got ids=%v err=%v", ids, err)
	}
}

func TestUpdateKnowledge_ClearsOldFTSAndSkipsGhostKeys(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	rec1, err := s.SaveKnowledge("docs", "k1", "Title", "zebra", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	oldChunkID := rec1.ChunkIDs[0]

	newContent := "pineapple"
	if _, err := s.UpdateKnowledge("docs", "k1", types.KnowledgeUpdateRequest{Content: &newContent}); err != nil {
		t.Fatal(err)
	}

	if ids := searchKnowledgeIDs(t, s, "docs", "zebra"); len(ids) != 0 {
		t.Fatalf("expected old term zebra to stop matching after update, got %v", ids)
	}
	resp, err := s.SearchKnowledge("docs", "pineapple", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || !strings.Contains(resp.Results[0].Snippet, "pineapple") {
		t.Fatalf("expected updated knowledge hit with snippet, got %+v", resp.Results)
	}

	// Inject stale FTS entries pointing at the mostly-deleted chunk, one in the
	// new namespace and one in the legacy shared namespace.
	if err := s.Update(func(tx KVTxn) error {
		if err := tx.Set([]byte("know:fts:zebra:"+coll.ID+":k1:"+oldChunkID), nil); err != nil {
			return err
		}
		return tx.Set([]byte(ftsPrefix+"zebra:"+coll.ID+":k1:"+oldChunkID), nil)
	}); err != nil {
		t.Fatal(err)
	}
	if ids := searchKnowledgeIDs(t, s, "docs", "zebra"); len(ids) != 0 {
		t.Fatalf("expected ghost FTS keys with missing chunks to be skipped, got %v", ids)
	}
}

func TestSearchFTS_IgnoresLegacyKnowledgeKeys(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	embID, err := s.Upsert("docs", "d1", []float32{1, 0, 0}, "zebra", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexFTS(coll.ID, embID, "zebra"); err != nil {
		t.Fatal(err)
	}
	// Legacy knowledge keys used the shared fts: namespace with a two-part
	// suffix (knowledgeID:chunkID).
	if err := s.Update(func(tx KVTxn) error {
		return tx.Set([]byte(ftsPrefix+"zebra:"+coll.ID+":k1:chunk1"), nil)
	}); err != nil {
		t.Fatal(err)
	}

	ids, err := s.SearchFTS(coll.ID, "zebra")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != embID {
		t.Fatalf("expected only embedding %s, got %v", embID, ids)
	}
}

func TestSearchKnowledge_FallsBackToLegacyFTSKeys(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.SaveKnowledge("docs", "k1", "Title", "zebra", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	chunkID := rec.ChunkIDs[0]

	// Simulate data indexed by an older version: legacy shared-prefix key only.
	if err := s.Update(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("know:fts:"))
		defer it.Close()
		var keys [][]byte
		for ; it.Valid(); it.Next() {
			c := make([]byte, len(it.Key()))
			copy(c, it.Key())
			keys = append(keys, c)
		}
		for _, k := range keys {
			tx.Delete(k)
		}
		return tx.Set([]byte(ftsPrefix+"zebra:"+coll.ID+":k1:"+chunkID), nil)
	}); err != nil {
		t.Fatal(err)
	}

	if ids := searchKnowledgeIDs(t, s, "docs", "zebra"); len(ids) != 1 || ids[0] != "k1" {
		t.Fatalf("expected legacy FTS key to keep knowledge searchable, got %v", ids)
	}
}

func TestRebuildFTSIndex_PreservesKnowledgeFTS(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	embID, err := s.Upsert("docs", "d1", []float32{1, 0, 0}, "zebra", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexFTS(coll.ID, embID, "zebra"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveKnowledge("docs", "k1", "Title", "quantum", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatal(err)
	}

	if err := s.RebuildFTSIndex("docs"); err != nil {
		t.Fatal(err)
	}

	if ids := searchKnowledgeIDs(t, s, "docs", "quantum"); len(ids) != 1 || ids[0] != "k1" {
		t.Fatalf("expected knowledge FTS to survive collection rebuild, got %v", ids)
	}
	ids, err := s.SearchFTS(coll.ID, "zebra")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != embID {
		t.Fatalf("expected collection FTS rebuilt for %s, got %v", embID, ids)
	}
}

func TestDeleteCollection_RemovesKnowledgeDataAndFTS(t *testing.T) {
	s := newIntegrationStore(t)
	coll, err := s.CreateCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveKnowledge("docs", "k1", "Title", "quantum", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatal(err)
	}
	embID, err := s.Upsert("docs", "d1", []float32{1, 0, 0}, "zebra", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexFTS(coll.ID, embID, "zebra"); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteCollection("docs"); err != nil {
		t.Fatal(err)
	}

	err = s.View(func(tx KVTxn) error {
		prefixes := []string{knowPrefix, knowChunkPrefix, knowFTSPrefix, ftsPrefix}
		for _, prefix := range prefixes {
			it := tx.NewIterator([]byte(prefix))
			for ; it.Valid(); it.Next() {
				key := string(it.Key())
				if strings.Contains(key, coll.ID) {
					it.Close()
					t.Fatalf("expected key %q to be removed with collection", key)
				}
			}
			it.Close()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRebuildKnowledgeFTSIndex(t *testing.T) {
	s := newIntegrationStore(t)
	if _, err := s.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveKnowledge("docs", "k1", "Title", "quantum", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatal(err)
	}
	// Corrupt the knowledge FTS namespace.
	if err := s.Update(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(knowFTSPrefix))
		defer it.Close()
		var keys [][]byte
		for ; it.Valid(); it.Next() {
			c := make([]byte, len(it.Key()))
			copy(c, it.Key())
			keys = append(keys, c)
		}
		for _, k := range keys {
			tx.Delete(k)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if ids := searchKnowledgeIDs(t, s, "docs", "quantum"); len(ids) != 0 {
		t.Fatalf("expected no results after FTS wipe, got %v", ids)
	}
	if err := s.RebuildKnowledgeFTSIndex("docs"); err != nil {
		t.Fatal(err)
	}
	if ids := searchKnowledgeIDs(t, s, "docs", "quantum"); len(ids) != 1 || ids[0] != "k1" {
		t.Fatalf("expected rebuilt knowledge FTS to match k1, got %v", ids)
	}
}

func TestKnowledgeColonIDsDoNotDeleteSiblings(t *testing.T) {
	s := newIntegrationStore(t)
	if _, err := s.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}

	parent, err := s.SaveKnowledge("docs", "doc", "Doc", "alpha", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := s.SaveKnowledge("docs", "doc:v2", "Doc V2", "beta", types.KnowledgeSaveRequest{})
	if err != nil {
		t.Fatal(err)
	}

	gotParent, err := s.GetKnowledge("docs", "doc")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotParent.ChunkIDs) != len(parent.ChunkIDs) {
		t.Fatalf("parent record loaded sibling chunks: got %v want %v", gotParent.ChunkIDs, parent.ChunkIDs)
	}

	updated := "gamma"
	if _, err := s.UpdateKnowledge("docs", "doc", types.KnowledgeUpdateRequest{Content: &updated}); err != nil {
		t.Fatal(err)
	}

	if ids := searchKnowledgeIDs(t, s, "docs", "beta"); len(ids) != 1 || ids[0] != "doc:v2" {
		t.Fatalf("updating doc removed sibling doc:v2 from search: %v", ids)
	}
	gotSibling, err := s.GetKnowledge("docs", "doc:v2")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotSibling.ChunkIDs) != len(sibling.ChunkIDs) {
		t.Fatalf("updating doc removed sibling chunks: got %v want %v", gotSibling.ChunkIDs, sibling.ChunkIDs)
	}

	if err := s.DeleteKnowledge("docs", "doc"); err != nil {
		t.Fatal(err)
	}
	if ids := searchKnowledgeIDs(t, s, "docs", "beta"); len(ids) != 1 || ids[0] != "doc:v2" {
		t.Fatalf("deleting doc removed sibling doc:v2 from search: %v", ids)
	}
	gotSibling, err = s.GetKnowledge("docs", "doc:v2")
	if err != nil {
		t.Fatalf("sibling record disappeared after deleting doc: %v", err)
	}
	if len(gotSibling.ChunkIDs) != len(sibling.ChunkIDs) {
		t.Fatalf("deleting doc removed sibling chunks: got %v want %v", gotSibling.ChunkIDs, sibling.ChunkIDs)
	}
}
