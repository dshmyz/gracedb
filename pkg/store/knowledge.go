package store

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dshmyz/gracedb/pkg/types"
)

const (
	knowPrefix      = "know:"
	knowChunkPrefix = "know:chunk:"
	// knowFTSPrefix is the dedicated inverted-index namespace for knowledge
	// chunks, kept separate from the collection embeddings' fts: namespace so
	// collection rebuild/delete operations cannot touch knowledge entries.
	knowFTSPrefix = "know:fts:"
)

// RebuildKnowledgeFTSIndex rebuilds a collection's knowledge FTS index from
// stored chunks, removing stale entries first.
func (s *BadgerStore) RebuildKnowledgeFTSIndex(collectionName string) error {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.Update(func(tx KVTxn) error {
		if err := deleteKnowledgeCollectionFTSTxn(tx, coll.ID); err != nil {
			return err
		}

		type chunkEntry struct {
			knowledgeID string
			chunkID     string
			content     string
		}
		prefix := []byte(fmt.Sprintf("%s%s:", knowChunkPrefix, coll.ID))
		it := tx.NewIterator(prefix)
		var entries []chunkEntry
		for ; it.Valid(); it.Next() {
			knowledgeID, chunkID, ok := splitKnowledgeChunkSuffix(string(it.Key()[len(prefix):]))
			if !ok {
				continue
			}
			var chunk struct {
				Content string `json:"content"`
			}
			if err := unmarshal(it.Value(), &chunk); err != nil {
				continue
			}
			entries = append(entries, chunkEntry{knowledgeID, chunkID, chunk.Content})
		}
		it.Close()

		for _, e := range entries {
			if err := indexKnowledgeFTSTxn(tx, coll.ID, e.knowledgeID, e.chunkID, Tokenize(e.content)); err != nil {
				return err
			}
		}
		return nil
	})
}

// indexKnowledgeFTSTxn indexes one knowledge chunk in the dedicated knowledge
// FTS namespace. Key format: know:fts:<term>:<collectionID>:<knowledgeID>:<chunkID>.
func indexKnowledgeFTSTxn(tx KVTxn, collectionID, knowledgeID, chunkID string, terms []string) error {
	for _, term := range terms {
		key := []byte(fmt.Sprintf("%s%s:%s:%s:%s", knowFTSPrefix, term, collectionID, knowledgeID, chunkID))
		if err := tx.Set(key, nil); err != nil {
			return err
		}
	}
	return nil
}

type storedKnowledgeChunk struct {
	ID       string   `json:"id"`
	Content  string   `json:"content"`
	FTSTerms []string `json:"fts_terms"`
}

// knowledgeChunkTerms returns the union of the terms recorded with a chunk and
// the terms derived from its content with the current tokenizer. This lets
// deletion remove keys indexed before a stored term list existed or before a
// tokenizer change.
func knowledgeChunkTerms(chunk storedKnowledgeChunk) []string {
	seen := make(map[string]bool)
	var terms []string
	add := func(list []string) {
		for _, term := range list {
			if term == "" || seen[term] {
				continue
			}
			seen[term] = true
			terms = append(terms, term)
		}
	}
	add(chunk.FTSTerms)
	add(Tokenize(chunk.Content))
	return terms
}

// splitKnowledgeChunkSuffix splits a "<knowledgeID>:<chunkID>" suffix. It
// reports false for suffixes without a colon, such as embedding IDs in the
// legacy shared fts: namespace.
func splitKnowledgeChunkSuffix(rest string) (knowledgeID, chunkID string, ok bool) {
	idx := strings.LastIndexByte(rest, ':')
	if idx <= 0 || idx >= len(rest)-1 {
		return "", "", false
	}
	return rest[:idx], rest[idx+1:], true
}

// deleteKeysMatching removes every key under prefix for which match returns
// true (nil match removes all). Keys are collected before deletion so backends
// that disallow modifying while iterating remain safe.
func deleteKeysMatching(tx KVTxn, prefix []byte, match func(string) bool) error {
	it := tx.NewIterator(prefix)
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		k := it.Key()
		if match != nil && !match(string(k)) {
			continue
		}
		cp := make([]byte, len(k))
		copy(cp, k)
		keys = append(keys, cp)
	}
	it.Close()
	for _, k := range keys {
		if err := tx.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// deleteKnowledgeChunksTxn removes one knowledge item's chunks together with
// their FTS entries in both the dedicated and legacy namespaces. Chunk keys and
// recorded terms drive deletion so sibling IDs sharing a colon-delimited prefix
// are untouched and no full FTS namespace scan is needed.
func deleteKnowledgeChunksTxn(tx KVTxn, collectionID, knowledgeID string) error {
	basePrefix := knowChunkPrefix + collectionID + ":"
	scanPrefix := []byte(basePrefix + knowledgeID)

	type chunkEntry struct {
		key     []byte
		chunkID string
		terms   []string
	}
	var chunks []chunkEntry

	it := tx.NewIterator(scanPrefix)
	for ; it.Valid(); it.Next() {
		fullKey := string(it.Key())
		if !strings.HasPrefix(fullKey, basePrefix) {
			continue
		}
		kid, chunkID, ok := splitKnowledgeChunkSuffix(fullKey[len(basePrefix):])
		if !ok || kid != knowledgeID {
			continue
		}
		entry := chunkEntry{
			key:     append([]byte(nil), it.Key()...),
			chunkID: chunkID,
		}
		var data storedKnowledgeChunk
		if err := unmarshal(it.Value(), &data); err == nil {
			entry.terms = knowledgeChunkTerms(data)
		}
		chunks = append(chunks, entry)
	}
	it.Close()

	for _, chunk := range chunks {
		for _, term := range chunk.terms {
			if err := tx.Delete([]byte(fmt.Sprintf("%s%s:%s:%s:%s", knowFTSPrefix, term, collectionID, knowledgeID, chunk.chunkID))); err != nil {
				return err
			}
			if err := tx.Delete([]byte(fmt.Sprintf("%s%s:%s:%s:%s", ftsPrefix, term, collectionID, knowledgeID, chunk.chunkID))); err != nil {
				return err
			}
		}
		if err := tx.Delete(chunk.key); err != nil {
			return err
		}
	}
	return nil
}

// isLegacyKnowledgeFTSKey reports whether a key in the shared fts: namespace
// belongs to a knowledge chunk (its suffix after the collection marker has a
// second segment) rather than to an embedding (single-segment embID).
func isLegacyKnowledgeFTSKey(key, collectionMarker string) bool {
	idx := strings.Index(key, collectionMarker)
	if idx < 0 {
		return false
	}
	return strings.Contains(key[idx+len(collectionMarker):], ":")
}

// deleteKnowledgeCollectionFTSTxn removes every knowledge FTS entry belonging
// to a collection, in both the current and legacy namespaces. Collection
// embedding FTS keys in the shared fts: namespace are left untouched.
func deleteKnowledgeCollectionFTSTxn(tx KVTxn, collectionID string) error {
	marker := ":" + collectionID + ":"
	if err := deleteKeysMatching(tx, []byte(knowFTSPrefix), func(k string) bool {
		return strings.Contains(k, marker)
	}); err != nil {
		return err
	}
	return deleteKeysMatching(tx, []byte(ftsPrefix), func(k string) bool {
		return isLegacyKnowledgeFTSKey(k, marker)
	})
}

// writeKnowledgeChunksTxn stores a knowledge item's chunks and indexes their
// content for FTS. Callers must clear existing chunks and FTS entries first.
func writeKnowledgeChunksTxn(tx KVTxn, collectionID, collectionName, knowledgeID string, chunks []types.Chunk) ([]string, error) {
	chunkIDs := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		chunkKey := []byte(fmt.Sprintf("%s%s:%s:%s", knowChunkPrefix, collectionID, knowledgeID, chunk.ID))
		terms := Tokenize(chunk.Content)
		chunkData, err := marshal(map[string]interface{}{
			"id":           chunk.ID,
			"knowledge_id": knowledgeID,
			"content":      chunk.Content,
			"start":        chunk.Start,
			"end":          chunk.End,
			"collection":   collectionName,
			"fts_terms":    terms,
		})
		if err != nil {
			return nil, err
		}
		if err := tx.Set(chunkKey, chunkData); err != nil {
			return nil, err
		}
		if err := indexKnowledgeFTSTxn(tx, collectionID, knowledgeID, chunk.ID, terms); err != nil {
			return nil, err
		}
		chunkIDs = append(chunkIDs, chunk.ID)
	}
	return chunkIDs, nil
}

// SaveKnowledge stores or replaces a knowledge item and its chunks.
func (s *BadgerStore) SaveKnowledge(collectionName, knowledgeID, title, content string, req types.KnowledgeSaveRequest) (*types.KnowledgeRecord, error) {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}

	chunkSize := req.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 500
	}
	chunkOverlap := req.ChunkOverlap
	if chunkOverlap <= 0 {
		chunkOverlap = chunkSize / 4
	}

	// Check existing version.
	existing, _ := s.loadKnowledgeRecordTxn(coll.ID, knowledgeID)
	version := 1
	if existing != nil {
		version = existing.Version + 1
	}

	chunks := ChunkBySize(content, chunkSize, chunkOverlap)

	s.mu.Lock()
	defer s.mu.Unlock()

	var chunkIDs []string
	now := time.Now()

	err = s.Update(func(tx KVTxn) error {
		// Replace semantics: clear any previous chunks and FTS entries.
		if err := deleteKnowledgeChunksTxn(tx, coll.ID, knowledgeID); err != nil {
			return err
		}

		// Save knowledge record.
		record := &types.KnowledgeRecord{
			ID:         knowledgeID,
			Title:      title,
			Content:    content,
			SourceURL:  req.SourceURL,
			Author:     req.Author,
			Collection: collectionName,
			Metadata:   req.Metadata,
			Entities:   req.Entities,
			Version:    version,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if existing != nil {
			record.CreatedAt = existing.CreatedAt
		}

		recordData, err := marshal(record)
		if err != nil {
			return err
		}
		if err := tx.Set([]byte(fmt.Sprintf("%s%s:%s", knowPrefix, coll.ID, knowledgeID)), recordData); err != nil {
			return err
		}

		// Save each chunk as an embedding-like entry and index for FTS.
		ids, err := writeKnowledgeChunksTxn(tx, coll.ID, collectionName, knowledgeID, chunks)
		if err != nil {
			return err
		}
		chunkIDs = ids
		return nil
	})
	if err != nil {
		return nil, err
	}

	record := &types.KnowledgeRecord{
		ID:         knowledgeID,
		Title:      title,
		Content:    content,
		SourceURL:  req.SourceURL,
		Author:     req.Author,
		Collection: collectionName,
		Metadata:   req.Metadata,
		Entities:   req.Entities,
		ChunkIDs:   chunkIDs,
		Version:    version,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if existing != nil {
		record.CreatedAt = existing.CreatedAt
	}
	return record, nil
}

// GetKnowledge fetches a knowledge item by ID.
func (s *BadgerStore) GetKnowledge(collectionName, knowledgeID string) (*types.KnowledgeRecord, error) {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}

	var record *types.KnowledgeRecord
	err = s.View(func(tx KVTxn) error {
		record, err = s.loadKnowledgeRecordTxn(coll.ID, knowledgeID)
		return err
	})
	return record, err
}

// UpdateKnowledge updates a knowledge item.
func (s *BadgerStore) UpdateKnowledge(collectionName, knowledgeID string, req types.KnowledgeUpdateRequest) (*types.KnowledgeRecord, error) {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}

	existing, err := s.loadKnowledgeRecordTxn(coll.ID, knowledgeID)
	if err != nil {
		return nil, err
	}

	title := existing.Title
	if req.Title != nil {
		title = *req.Title
	}
	content := existing.Content
	if req.Content != nil {
		content = *req.Content
	}
	sourceURL := existing.SourceURL
	if req.SourceURL != nil {
		sourceURL = *req.SourceURL
	}
	author := existing.Author
	if req.Author != nil {
		author = *req.Author
	}
	metadata := existing.Metadata
	if req.Metadata != nil {
		metadata = cloneMap(existing.Metadata, req.Metadata)
	}

	chunkSize := 500
	if req.ChunkSize != nil {
		chunkSize = *req.ChunkSize
	}
	chunkOverlap := chunkSize / 4
	if req.ChunkOverlap != nil {
		chunkOverlap = *req.ChunkOverlap
	}

	chunks := ChunkBySize(content, chunkSize, chunkOverlap)

	s.mu.Lock()
	defer s.mu.Unlock()

	var chunkIDs []string
	now := time.Now()

	err = s.Update(func(tx KVTxn) error {
		// Delete old chunks and their FTS entries before writing the new set.
		if err := deleteKnowledgeChunksTxn(tx, coll.ID, knowledgeID); err != nil {
			return err
		}

		// Save updated record.
		record := &types.KnowledgeRecord{
			ID:         knowledgeID,
			Title:      title,
			Content:    content,
			SourceURL:  sourceURL,
			Author:     author,
			Collection: collectionName,
			Metadata:   metadata,
			Entities:   existing.Entities,
			Version:    existing.Version + 1,
			CreatedAt:  existing.CreatedAt,
			UpdatedAt:  now,
		}

		recordData, err := marshal(record)
		if err != nil {
			return err
		}
		if err := tx.Set([]byte(fmt.Sprintf("%s%s:%s", knowPrefix, coll.ID, knowledgeID)), recordData); err != nil {
			return err
		}

		// Save new chunks.
		ids, err := writeKnowledgeChunksTxn(tx, coll.ID, collectionName, knowledgeID, chunks)
		if err != nil {
			return err
		}
		chunkIDs = ids
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &types.KnowledgeRecord{
		ID:         knowledgeID,
		Title:      title,
		Content:    content,
		SourceURL:  sourceURL,
		Author:     author,
		Collection: collectionName,
		Metadata:   metadata,
		Entities:   existing.Entities,
		ChunkIDs:   chunkIDs,
		Version:    existing.Version + 1,
		CreatedAt:  existing.CreatedAt,
		UpdatedAt:  now,
	}, nil
}

// DeleteKnowledge removes a knowledge item and its chunks/FTS entries.
func (s *BadgerStore) DeleteKnowledge(collectionName, knowledgeID string) error {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.Update(func(tx KVTxn) error {
		// Delete knowledge record.
		if err := tx.Delete([]byte(fmt.Sprintf("%s%s:%s", knowPrefix, coll.ID, knowledgeID))); err != nil {
			return err
		}

		// Delete chunks and FTS entries (current and legacy namespaces).
		return deleteKnowledgeChunksTxn(tx, coll.ID, knowledgeID)
	})
}

// SearchKnowledge searches knowledge chunks and aggregates by knowledge item.
func (s *BadgerStore) SearchKnowledge(collectionName, query string, topK int) (*types.KnowledgeSearchResponse, error) {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}

	if topK <= 0 {
		topK = 10
	}

	// Search FTS for chunks matching query.
	tokens := Tokenize(query)
	if len(tokens) == 0 {
		return &types.KnowledgeSearchResponse{Query: query}, nil
	}

	// Collect matching chunk IDs with scores. Each candidate is verified
	// against its stored chunk so stale FTS keys cannot produce ghost hits, and
	// the chunk content supplies the result snippet.
	type scoredChunk struct {
		knowledgeID string
		chunkID     string
		content     string
		score       float64
	}
	var matchedChunks []scoredChunk

	for _, term := range tokens {
		err := s.View(func(tx KVTxn) error {
			seen := make(map[string]bool)
			add := func(knowledgeID, chunkID string) error {
				dedupeKey := knowledgeID + "\x00" + chunkID
				if seen[dedupeKey] {
					return nil
				}
				chunkKey := []byte(fmt.Sprintf("%s%s:%s:%s", knowChunkPrefix, coll.ID, knowledgeID, chunkID))
				val, err := tx.Get(chunkKey)
				if err != nil {
					if err == ErrKVNotFound {
						return nil
					}
					return err
				}
				var chunk struct {
					Content string `json:"content"`
				}
				if err := unmarshal(val, &chunk); err != nil {
					return nil
				}
				seen[dedupeKey] = true
				matchedChunks = append(matchedChunks, scoredChunk{
					knowledgeID: knowledgeID,
					chunkID:     chunkID,
					content:     chunk.Content,
					score:       1.0,
				})
				return nil
			}

			// Current dedicated knowledge FTS namespace.
			prefix := []byte(knowFTSPrefix + term + ":" + coll.ID + ":")
			it := tx.NewIterator(prefix)
			for ; it.Valid(); it.Next() {
				knowledgeID, chunkID, ok := splitKnowledgeChunkSuffix(string(it.Key()[len(prefix):]))
				if !ok {
					continue
				}
				if err := add(knowledgeID, chunkID); err != nil {
					it.Close()
					return err
				}
			}
			it.Close()

			// Legacy shared fts: namespace written by older versions.
			legacyPrefix := []byte(ftsPrefix + term + ":" + coll.ID + ":")
			lit := tx.NewIterator(legacyPrefix)
			for ; lit.Valid(); lit.Next() {
				knowledgeID, chunkID, ok := splitKnowledgeChunkSuffix(string(lit.Key()[len(legacyPrefix):]))
				if !ok {
					continue
				}
				if err := add(knowledgeID, chunkID); err != nil {
					lit.Close()
					return err
				}
			}
			lit.Close()
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if len(matchedChunks) == 0 {
		return &types.KnowledgeSearchResponse{Query: query}, nil
	}

	// Aggregate by knowledgeID.
	type knowledgeHit struct {
		knowledgeID string
		chunkIDs    []string
		snippets    []string
		score       float64
	}
	hitsMap := make(map[string]*knowledgeHit)
	for _, mc := range matchedChunks {
		h, ok := hitsMap[mc.knowledgeID]
		if !ok {
			h = &knowledgeHit{knowledgeID: mc.knowledgeID}
			hitsMap[mc.knowledgeID] = h
		}
		h.chunkIDs = append(h.chunkIDs, mc.chunkID)
		h.snippets = append(h.snippets, truncateString(mc.content, 200))
		h.score += mc.score
	}

	// Load knowledge records.
	var results []types.KnowledgeSearchHit
	for _, h := range hitsMap {
		record, err := s.loadKnowledgeRecordTxn(coll.ID, h.knowledgeID)
		if err != nil {
			continue
		}
		snippet := ""
		if len(h.snippets) > 0 {
			snippet = h.snippets[0]
		}
		results = append(results, types.KnowledgeSearchHit{
			KnowledgeID: h.knowledgeID,
			Title:       record.Title,
			SourceURL:   record.SourceURL,
			Author:      record.Author,
			Snippet:     snippet,
			Score:       h.score,
			ChunkIDs:    h.chunkIDs,
			Entities:    record.Entities,
			Metadata:    record.Metadata,
		})
	}

	// Sort by score descending.
	for i := 0; i < len(results)-1; i++ {
		for j := i + 1; j < len(results); j++ {
			if results[j].Score > results[i].Score {
				results[i], results[j] = results[j], results[i]
			}
		}
	}

	if len(results) > topK {
		results = results[:topK]
	}

	return &types.KnowledgeSearchResponse{
		Query:   query,
		Results: results,
	}, nil
}

func (s *BadgerStore) loadKnowledgeRecordTxn(collectionID, knowledgeID string) (*types.KnowledgeRecord, error) {
	var record *types.KnowledgeRecord
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get([]byte(fmt.Sprintf("%s%s:%s", knowPrefix, collectionID, knowledgeID)))
		if err != nil {
			if err == ErrKVNotFound {
				return types.ErrNotFound
			}
			return err
		}

		record = &types.KnowledgeRecord{}
		if err := unmarshal(val, record); err != nil {
			return err
		}

		// Load chunk IDs belonging exactly to this knowledge ID.
		basePrefix := fmt.Sprintf("%s%s:", knowChunkPrefix, collectionID)
		chunkPrefix := basePrefix + knowledgeID
		chunkIt := tx.NewIterator([]byte(chunkPrefix))
		defer chunkIt.Close()
		for ; chunkIt.Valid(); chunkIt.Next() {
			chunkKey := string(chunkIt.Key())
			if !strings.HasPrefix(chunkKey, basePrefix) {
				continue
			}
			kid, chunkID, ok := splitKnowledgeChunkSuffix(chunkKey[len(basePrefix):])
			if !ok || kid != knowledgeID {
				continue
			}
			record.ChunkIDs = append(record.ChunkIDs, chunkID)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return record, nil
}

func cloneMap(base map[string]string, overrides map[string]string) map[string]string {
	out := make(map[string]string)
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overrides {
		out[k] = v
	}
	return out
}

func truncateString(s string, maxLen int) string {
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxLen]) + "..."
}
