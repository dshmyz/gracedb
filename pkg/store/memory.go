package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
	"github.com/google/uuid"
)

const (
	memPrefix     = "mem:"
	memVecPrefix  = "mem:vec:"
	memFTSPrefix  = "mem:fts:"
	memContPrefix = "mem:content:"
	memIdxPrefix  = "mem:idx:"
)

// resolveMemoryBucket determines the bucket ID for a memory.
func resolveMemoryBucket(req *types.MemorySaveRequest) (scope, bucketID string, err error) {
	namespace := req.Namespace
	if namespace == "" {
		namespace = "default"
	}
	scope = strings.ToLower(strings.TrimSpace(req.Scope))

	switch scope {
	case "":
		if strings.TrimSpace(req.SessionID) != "" {
			scope = types.MemoryScopeSession
		} else if strings.TrimSpace(req.UserID) != "" {
			scope = types.MemoryScopeUser
		} else {
			scope = types.MemoryScopeGlobal
		}
	case types.MemoryScopeGlobal, types.MemoryScopeUser, types.MemoryScopeSession:
	default:
		return "", "", fmt.Errorf("unsupported memory scope: %s", scope)
	}

	switch scope {
	case types.MemoryScopeGlobal:
		return scope, fmt.Sprintf("memory:%s:%s", scope, namespace), nil
	case types.MemoryScopeUser:
		if strings.TrimSpace(req.UserID) == "" {
			return "", "", fmt.Errorf("user_id is required for %s scope", scope)
		}
		return scope, fmt.Sprintf("memory:%s:%s:%s", scope, req.UserID, namespace), nil
	case types.MemoryScopeSession:
		if strings.TrimSpace(req.SessionID) == "" {
			return "", "", fmt.Errorf("session_id is required for %s scope", scope)
		}
		return scope, fmt.Sprintf("memory:%s:%s:%s", scope, req.SessionID, namespace), nil
	}
	return "", "", fmt.Errorf("unsupported scope: %s", scope)
}

// SaveMemory stores a memory record.
func (s *BadgerStore) SaveMemory(req types.MemorySaveRequest) (*types.MemoryRecord, error) {
	if req.MemoryID == "" {
		req.MemoryID = uuid.New().String()
	}
	if strings.TrimSpace(req.Content) == "" {
		return nil, fmt.Errorf("memory content cannot be empty")
	}

	scope, bucketID, err := resolveMemoryBucket(&req)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	metadata := cloneAnyMap(req.Metadata)
	metadata["kind"] = "memory"
	metadata["user_id"] = req.UserID
	metadata["session_id"] = req.SessionID
	metadata["scope"] = scope
	metadata["namespace"] = req.Namespace
	if metadata["namespace"] == "" {
		metadata["namespace"] = "default"
	}
	role := req.Role
	if role == "" {
		role = "memory"
	}
	metadata["role"] = role
	metadata["importance"] = req.Importance
	metadata["ttl_seconds"] = req.TTLSeconds
	metadata["created_at"] = now.Format(time.RFC3339Nano)
	metadata["updated_at"] = now.Format(time.RFC3339Nano)

	var expiresAt *time.Time
	if req.TTLSeconds > 0 {
		exp := now.Add(time.Duration(req.TTLSeconds) * time.Second)
		expiresAt = &exp
		metadata["expires_at"] = exp.Format(time.RFC3339)
	}

	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}

	record := &types.MemoryRecord{
		ID:         req.MemoryID,
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		Scope:      scope,
		Namespace:  metadata["namespace"].(string),
		Role:       role,
		Content:    req.Content,
		Vector:     req.Vector,
		Metadata:   metadata,
		Importance: req.Importance,
		TTLSeconds: req.TTLSeconds,
		ExpiresAt:  expiresAt,
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	err = s.Update(func(tx KVTxn) error {
		memKey := []byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, req.MemoryID))
		if err := tx.Set(memKey, metadataJSON); err != nil {
			return err
		}

		// Also store full content in a content key.
		contentKey := []byte(fmt.Sprintf("%s%s:%s", memContPrefix, bucketID, req.MemoryID))
		if err := tx.Set(contentKey, []byte(req.Content)); err != nil {
			return err
		}
		if err := deleteMemoryFTSEntries(tx, bucketID, req.MemoryID); err != nil {
			return err
		}
		if err := indexMemoryFTSTxn(tx, bucketID, req.MemoryID, req.Content); err != nil {
			return err
		}
		if len(req.Vector) > 0 {
			if err := checkDimTxn(tx,
				memoryDimKey(bucketID),
				memoryModelKey(bucketID),
				[]byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID)),
				len(req.Vector), s.embedderModel()); err != nil {
				return err
			}
			vecKey := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, req.MemoryID))
			if err := tx.Set(vecKey, vectorToBytes(req.Vector)); err != nil {
				return err
			}
		}

		// Index: memoryID -> bucketID for lookup by ID alone.
		idxKey := []byte(fmt.Sprintf(memIdxPrefix+"%s", req.MemoryID))
		return tx.Set(idxKey, []byte(bucketID))
	})
	if err != nil {
		return nil, err
	}
	if len(req.Vector) > 0 {
		s.idxManager.Upsert(memoryIndexKey(bucketID), req.MemoryID, req.Vector)
	}
	return record, err
}

// GetMemory fetches a memory record by ID.
func (s *BadgerStore) GetMemory(memoryID string) (*types.MemoryRecord, error) {
	var record *types.MemoryRecord
	err := s.View(func(tx KVTxn) error {
		var err error
		record, err = s.loadMemory(tx, memoryID)
		return err
	})
	return record, err
}

// UpdateMemory updates a memory record.
func (s *BadgerStore) UpdateMemory(req types.MemoryUpdateRequest) (*types.MemoryRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var record *types.MemoryRecord
	err := s.Update(func(tx KVTxn) error {
		var err error
		record, err = s.loadMemory(tx, req.MemoryID)
		if err != nil {
			return err
		}

		if req.Content != nil {
			record.Content = *req.Content
		}
		if req.Vector != nil {
			record.Vector = req.Vector
		}
		if req.Importance != nil {
			record.Importance = *req.Importance
		}
		if req.TTLSeconds != nil {
			record.TTLSeconds = *req.TTLSeconds
		}
		if req.Metadata != nil {
			for k, v := range req.Metadata {
				record.Metadata[k] = v
			}
		}

		// Recalculate expires_at.
		if record.TTLSeconds > 0 {
			exp := time.Now().Add(time.Duration(record.TTLSeconds) * time.Second)
			record.ExpiresAt = &exp
			record.Metadata["expires_at"] = exp.Format(time.RFC3339)
		}

		record.Metadata["importance"] = record.Importance
		record.Metadata["ttl_seconds"] = record.TTLSeconds
		record.UpdatedAt = time.Now()
		record.Metadata["updated_at"] = record.UpdatedAt.Format(time.RFC3339Nano)

		metadataJSON, err := json.Marshal(record.Metadata)
		if err != nil {
			return err
		}

		bucketID, err := extractBucketIDFromMemoryID(tx, req.MemoryID)
		if err != nil {
			return err
		}
		memKey := []byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, req.MemoryID))
		if err := tx.Set(memKey, metadataJSON); err != nil {
			return err
		}

		contentKey := []byte(fmt.Sprintf("%s%s:%s", memContPrefix, bucketID, req.MemoryID))
		if err := tx.Set(contentKey, []byte(record.Content)); err != nil {
			return err
		}
		if req.Content != nil {
			if err := deleteMemoryFTSEntries(tx, bucketID, req.MemoryID); err != nil {
				return err
			}
			if err := indexMemoryFTSTxn(tx, bucketID, req.MemoryID, record.Content); err != nil {
				return err
			}
		}
		vecKey := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, req.MemoryID))
		if req.Vector != nil {
			if len(req.Vector) == 0 {
				if err := tx.Delete(vecKey); err != nil {
					return err
				}
				return clearMemoryDimIfNoVectorsTxn(tx, bucketID)
			}
			if err := checkDimTxn(tx,
				memoryDimKey(bucketID),
				memoryModelKey(bucketID),
				[]byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID)),
				len(req.Vector), s.embedderModel()); err != nil {
				return err
			}
			return tx.Set(vecKey, vectorToBytes(req.Vector))
		}
		return nil
	})
	if err == nil && req.Vector != nil && record != nil {
		bucketID, bucketErr := s.memoryBucketID(record.ID)
		if bucketErr == nil {
			if len(req.Vector) == 0 {
				s.idxManager.Remove(memoryIndexKey(bucketID), record.ID)
			} else {
				s.idxManager.Upsert(memoryIndexKey(bucketID), record.ID, req.Vector)
			}
		}
	}
	return record, err
}

// DeleteMemory removes a memory record by ID.
func (s *BadgerStore) DeleteMemory(memoryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var bucketID string
	if err := s.Update(func(tx KVTxn) error {
		var err error
		bucketID, err = extractBucketIDFromMemoryID(tx, memoryID)
		if err != nil {
			if err == ErrKVNotFound {
				return types.ErrNotFound
			}
			return err
		}
		keys := [][]byte{
			[]byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, memoryID)),
			[]byte(fmt.Sprintf("%s%s:%s", memContPrefix, bucketID, memoryID)),
			[]byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, memoryID)),
			[]byte(fmt.Sprintf(memIdxPrefix+"%s", memoryID)),
		}
		for _, k := range keys {
			tx.Delete(k)
		}
		if err := deleteMemoryFTSEntries(tx, bucketID, memoryID); err != nil {
			return err
		}
		return clearMemoryDimIfEmptyTxn(tx, bucketID)
	}); err != nil {
		return err
	}
	s.idxManager.Remove(memoryIndexKey(bucketID), memoryID)
	return nil
}

// SearchMemory searches memories in a bucket using semantic and lexical signals.
func (s *BadgerStore) SearchMemory(req types.MemorySearchRequest) (*types.MemorySearchResponse, error) {
	scope, bucketID, err := resolveMemoryBucket(&types.MemorySaveRequest{
		UserID:    req.UserID,
		SessionID: req.SessionID,
		Scope:     req.Scope,
		Namespace: req.Namespace,
	})
	if err != nil {
		return nil, err
	}
	_ = scope

	if len(req.QueryVector) > 0 {
		if err := s.validateDim(memoryDimKey(bucketID),
			memoryModelKey(bucketID),
			[]byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID)),
			len(req.QueryVector), s.embedderModel()); err != nil {
			return nil, err
		}
	}

	if req.TopK <= 0 {
		req.TopK = 5
	}

	hasLexicalQuery := strings.TrimSpace(req.Query) != ""
	if !hasLexicalQuery && len(req.QueryVector) == 0 {
		// No query signal: list the bucket's memories (newest first) instead of
		// returning nothing. This backs flows like ListDiaryEntries.
		return s.listBucketMemories(req, bucketID)
	}

	ctx := req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	weights := memorySearchWeights(req)

	type memoryScore struct {
		memoryID        string
		finalScore      float64
		semanticScore   float64
		lexicalScore    float64
		strengthScore   float64
		importanceScore float64
		recencyScore    float64
	}
	matched := make(map[string]*memoryScore)
	ensureScore := func(memoryID string) *memoryScore {
		score, ok := matched[memoryID]
		if !ok {
			score = &memoryScore{memoryID: memoryID}
			matched[memoryID] = score
		}
		return score
	}

	if len(req.QueryVector) > 0 {
		vectorScores, err := s.searchMemoryVectors(ctx, bucketID, req.QueryVector, req.TopK*4)
		if err != nil {
			return nil, err
		}
		for memoryID, score := range vectorScores {
			ms := ensureScore(memoryID)
			ms.semanticScore = float64(score)
		}
	}

	if hasLexicalQuery {
		lexicalScores, err := s.searchMemoryFTS(ctx, bucketID, req.Query)
		if err != nil {
			return nil, err
		}
		for memoryID, score := range lexicalScores {
			ms := ensureScore(memoryID)
			ms.lexicalScore = score
		}
	}

	if len(matched) == 0 {
		return &types.MemorySearchResponse{Query: req.Query}, nil
	}

	candidates := make([]*memoryScore, 0, len(matched))
	records := make(map[string]*types.MemoryRecord, len(matched))
	now := time.Now()
	for _, score := range matched {
		var rec *types.MemoryRecord
		err := s.View(func(tx KVTxn) error {
			var err error
			rec, err = s.loadMemory(tx, score.memoryID)
			return err
		})
		if err != nil || rec == nil || memoryExpired(rec) {
			continue
		}
		if rec.Archived && !req.IncludeArchived {
			continue
		}
		if !matchesMetadataFilter(rec, req.MetadataFilter) {
			continue
		}
		recencyScore := memoryRecencyScore(rec, now, memoryRecencyHalfLife(req))
		score.strengthScore = rec.StrengthWith(now, s.getStrengthCfg())
		score.importanceScore = clamp01(rec.Importance)
		score.recencyScore = recencyScore
		score.finalScore = score.semanticScore*weights.semantic +
			score.lexicalScore*weights.lexical +
			score.strengthScore*weights.importance +
			score.recencyScore*weights.recency
		records[score.memoryID] = rec
		candidates = append(candidates, score)
	}
	if len(candidates) == 0 {
		return &types.MemorySearchResponse{Query: req.Query}, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].finalScore > candidates[j].finalScore
	})
	if len(candidates) > req.TopK {
		candidates = candidates[:req.TopK]
	}

	var results []types.MemorySearchHit
	for _, sm := range candidates {
		rec := records[sm.memoryID]
		if rec == nil {
			continue
		}
		results = append(results, types.MemorySearchHit{
			Memory:          *rec,
			Score:           sm.finalScore,
			FinalScore:      sm.finalScore,
			SemanticScore:   sm.semanticScore,
			LexicalScore:    sm.lexicalScore,
			StrengthScore:   sm.strengthScore,
			ImportanceScore: sm.importanceScore,
			RecencyScore:    sm.recencyScore,
		})
	}

	return &types.MemorySearchResponse{
		Query:   req.Query,
		Results: results,
	}, nil
}

// matchesMetadataFilter reports whether rec's Metadata satisfies all key/value
// pairs in filter (AND semantics). A nil or empty filter matches everything. A
// memory matches only when, for every filter key, its own Metadata contains an
// equal value. Numeric values are compared with float tolerance because stored
// metadata is round-tripped through JSON (numbers decode as float64).
func matchesMetadataFilter(rec *types.MemoryRecord, filter map[string]any) bool {
	if len(filter) == 0 {
		return true
	}
	for key, want := range filter {
		got, ok := rec.Metadata[key]
		if !ok {
			return false
		}
		if !metadataValueEqual(got, want) {
			return false
		}
	}
	return true
}

// metadataValueEqual compares two metadata values, treating numeric scalars as
// equal across int/float types within a small epsilon.
func metadataValueEqual(got, want any) bool {
	gotF, gotNum := asFloat(got)
	wantF, wantNum := asFloat(want)
	if gotNum && wantNum {
		return gotF == wantF
	}
	return got == want
}

// asFloat returns v as a float64 if v is a numeric scalar.
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// listBucketMemories lists all non-expired memories in a bucket, ranked by
// strength (then recency as a tiebreaker). It is used when SearchMemory is
// called with no query and no query vector, so "list everything" flows (e.g.
// ListDiaryEntries) work instead of returning nothing. Archived memories are
// hidden unless IncludeArchived is set.
func (s *BadgerStore) listBucketMemories(req types.MemorySearchRequest, bucketID string) (*types.MemorySearchResponse, error) {
	memIDs, err := s.scanBucketMemoryIDs(bucketID)
	if err != nil {
		return nil, err
	}

	type candidate struct {
		record   *types.MemoryRecord
		strength float64
		score    float64
	}
	now := time.Now()
	halfLife := memoryRecencyHalfLife(req)
	weights := memorySearchWeights(req)

	cands := make([]candidate, 0, len(memIDs))
	for _, id := range memIDs {
		var rec *types.MemoryRecord
		err := s.View(func(tx KVTxn) error {
			var err error
			rec, err = s.loadMemory(tx, id)
			return err
		})
		if err != nil || rec == nil || memoryExpired(rec) {
			continue
		}
		if rec.Archived && !req.IncludeArchived {
			continue
		}
		if !matchesMetadataFilter(rec, req.MetadataFilter) {
			continue
		}
		strength := rec.StrengthWith(now, s.getStrengthCfg())
		recency := memoryRecencyScore(rec, now, halfLife)
		score := strength*weights.importance + recency*weights.recency
		cands = append(cands, candidate{record: rec, strength: strength, score: score})
	}

	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].score > cands[j].score
	})
	if len(cands) > req.TopK {
		cands = cands[:req.TopK]
	}

	results := make([]types.MemorySearchHit, 0, len(cands))
	for _, c := range cands {
		results = append(results, types.MemorySearchHit{
			Memory:        *c.record,
			Score:         c.score,
			FinalScore:    c.score,
			StrengthScore: c.strength,
		})
	}
	return &types.MemorySearchResponse{Query: req.Query, Results: results}, nil
}

// scanBucketMemoryIDs returns the memory IDs stored under the given bucket
// prefix, keyed as "mem:<bucketID>:<memoryID>".
func (s *BadgerStore) scanBucketMemoryIDs(bucketID string) ([]string, error) {
	var ids []string
	prefix := []byte(fmt.Sprintf("%s%s:", memPrefix, bucketID))
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			ids = append(ids, string(key[len(prefix):]))
		}
		return nil
	})
	return ids, err
}

// EnumMemoryBuckets returns the de-duplicated set of memory buckets that
// currently hold at least one memory. It derives the set from the mem:idx:
// reverse index (each entry maps a memoryID to its bucketID), so a bucket is
// reported iff it has live memories regardless of scope/user/namespace. Order
// is unspecified.
func (s *BadgerStore) EnumMemoryBuckets() ([]string, error) {
	seen := make(map[string]struct{})
	var buckets []string
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(memIdxPrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			bucket := string(it.Value())
			if _, ok := seen[bucket]; ok {
				continue
			}
			seen[bucket] = struct{}{}
			buckets = append(buckets, bucket)
		}
		return nil
	})
	return buckets, err
}

// RebuildMemoryFTSIndex rebuilds a memory bucket's inverted (mem:fts:) index
// from stored content, deleting stale keys first. Memory FTS uses its own
// mem:fts: prefix namespace, separate from collection fts:, so this cannot be
// served by RebuildFTSIndex. It mirrors that method for the memory domain.
func (s *BadgerStore) RebuildMemoryFTSIndex(bucketID string) error {
	return s.Update(func(tx KVTxn) error {
		if err := deleteBucketMemoryFTSTxn(tx, bucketID); err != nil {
			return err
		}

		// Rebuild from stored content keys.
		prefix := []byte(fmt.Sprintf("%s%s:", memContPrefix, bucketID))
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			memoryID := string(key[len(prefix):])
			content := string(it.Value())
			if content == "" {
				continue
			}
			if err := indexMemoryFTSTxn(tx, bucketID, memoryID, content); err != nil {
				return err
			}
		}
		return nil
	})
}

// deleteBucketMemoryFTSTxn removes every mem:fts: key belonging to a bucket.
func deleteBucketMemoryFTSTxn(tx KVTxn, bucketID string) error {
	it := tx.NewIterator([]byte(memFTSPrefix))
	defer it.Close()
	var keys [][]byte
	marker := ":" + bucketID + ":"
	for ; it.Valid(); it.Next() {
		key := it.Key()
		if strings.Contains(string(key), marker) {
			c := make([]byte, len(key))
			copy(c, key)
			keys = append(keys, c)
		}
	}
	for _, k := range keys {
		tx.Delete(k)
	}
	return nil
}

func (s *BadgerStore) loadMemory(tx KVTxn, memoryID string) (*types.MemoryRecord, error) {
	// Look up bucket ID via index.
	idxKey := []byte(fmt.Sprintf(memIdxPrefix+"%s", memoryID))
	idxVal, err := tx.Get(idxKey)
	if err != nil {
		if err == ErrKVNotFound {
			return nil, types.ErrNotFound
		}
		return nil, err
	}

	var bucketID string
	bucketID = string(idxVal)

	memKey := []byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, memoryID))
	metaVal, err := tx.Get(memKey)
	if err != nil {
		if err == ErrKVNotFound {
			return nil, types.ErrNotFound
		}
		return nil, err
	}

	var metadata map[string]any
	if err := json.Unmarshal(metaVal, &metadata); err != nil {
		return nil, err
	}

	// Load content.
	contentKey := []byte(fmt.Sprintf("%s%s:%s", memContPrefix, bucketID, memoryID))
	var content string
	cVal, cErr := tx.Get(contentKey)
	if cErr == nil {
		content = string(cVal)
	}
	var vector []float32
	vecKey := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, memoryID))
	if vVal, vErr := tx.Get(vecKey); vErr == nil {
		vector = bytesToVector(vVal)
	}

	record := &types.MemoryRecord{
		ID:      memoryID,
		Content: content,
		Vector:  vector,
	}

	if v, ok := metadata["user_id"]; ok {
		if s, ok := v.(string); ok {
			record.UserID = s
		}
	}
	if v, ok := metadata["session_id"]; ok {
		if s, ok := v.(string); ok {
			record.SessionID = s
		}
	}
	if v, ok := metadata["scope"]; ok {
		if s, ok := v.(string); ok {
			record.Scope = s
		}
	}
	if v, ok := metadata["namespace"]; ok {
		if s, ok := v.(string); ok {
			record.Namespace = s
		}
	}
	if v, ok := metadata["role"]; ok {
		if s, ok := v.(string); ok {
			record.Role = s
		}
	}
	if v, ok := metadata["importance"]; ok {
		switch f := v.(type) {
		case float64:
			record.Importance = f
		case int:
			record.Importance = float64(f)
		}
	}
	if v, ok := metadata["ttl_seconds"]; ok {
		switch n := v.(type) {
		case float64:
			record.TTLSeconds = int(n)
		case int:
			record.TTLSeconds = n
		}
	}
	if v, ok := metadata["expires_at"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				record.ExpiresAt = &t
			}
		}
	}
	if v, ok := metadata["created_at"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				record.CreatedAt = t
			}
		}
	}
	if v, ok := metadata["updated_at"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				record.UpdatedAt = t
			}
		}
	}
	if v, ok := metadata["access_count"]; ok {
		switch n := v.(type) {
		case float64:
			record.AccessCount = uint64(n)
		case int:
			record.AccessCount = uint64(n)
		case uint64:
			record.AccessCount = n
		}
	}
	if v, ok := metadata["last_access_at"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				record.LastAccessAt = &t
			}
		}
	}
	if v, ok := metadata["archived"]; ok {
		if b, ok := v.(bool); ok {
			record.Archived = b
		}
	}
	record.Metadata = metadata

	return record, nil
}

func (s *BadgerStore) searchMemoryVectors(ctx context.Context, bucketID string, query []float32, topK int) (map[string]float32, error) {
	if topK <= 0 {
		topK = 5
	}

	key := memoryIndexKey(bucketID)
	searchIndex := func() (map[string]float32, bool, error) {
		s.mu.RLock()
		raw, used, err := s.idxManager.Search(key, query, topK, false)
		s.mu.RUnlock()
		if err != nil || !used {
			return nil, used, err
		}
		out := make(map[string]float32, len(raw))
		for _, r := range raw {
			if r.Score > 0 {
				out[r.ID] = r.Score
			}
		}
		return out, true, nil
	}

	if out, used, err := searchIndex(); err != nil {
		return nil, err
	} else if used {
		return out, nil
	}

	// Lazy hydration: build a complete bucket index from persisted vectors on
	// first search after a cold start, then serve the query from it.
	if err := s.idxManager.Ensure(ctx, key); err == nil {
		if out, used, err := searchIndex(); err != nil {
			return nil, err
		} else if used {
			return out, nil
		}
	}

	vectors, err := s.readMemoryVectors(ctx, bucketID)
	if err != nil {
		return nil, err
	}
	pairs := make([]pair, 0, len(vectors))
	for memoryID, vector := range vectors {
		if len(vector) != len(query) {
			continue
		}
		score := CosineSimilarity(query, vector)
		if score > 0 {
			pairs = append(pairs, pair{embID: memoryID, score: score})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].score > pairs[j].score
	})
	if len(pairs) > topK {
		pairs = pairs[:topK]
	}
	out := make(map[string]float32, len(pairs))
	for _, p := range pairs {
		out[p.embID] = p.score
	}
	return out, nil
}

func (s *BadgerStore) readMemoryVectors(ctx context.Context, bucketID string) (map[string][]float32, error) {
	vectors := make(map[string][]float32)
	prefix := []byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID))
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator(prefix)
		defer it.Close()
		var count int
		for ; it.Valid(); it.Next() {
			if count%100 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			count++
			key := it.Key()
			memoryID := string(key[len(prefix):])
			vec := bytesToVector(it.Value())
			if len(vec) == 0 {
				continue
			}
			vectors[memoryID] = vec
		}
		return nil
	})
	return vectors, err
}

func indexMemoryFTSTxn(tx KVTxn, bucketID, memoryID, content string) error {
	rawCounts := countRawTokens(content)
	counts := make(map[string]int)
	for token, count := range rawCounts {
		for _, syn := range expandSynonyms(token) {
			counts[syn] += count
		}
	}
	for term, count := range counts {
		if count > 255 {
			count = 255
		}
		key := []byte(fmt.Sprintf("%s%s:%s:%s", memFTSPrefix, term, bucketID, memoryID))
		if err := tx.Set(key, []byte{byte(count)}); err != nil {
			return err
		}
	}
	return nil
}

func deleteMemoryFTSEntries(tx KVTxn, bucketID, memoryID string) error {
	it := tx.NewIterator([]byte(memFTSPrefix))
	defer it.Close()
	suffix := ":" + bucketID + ":" + memoryID
	var toDelete [][]byte
	for ; it.Valid(); it.Next() {
		key := it.Key()
		if strings.HasSuffix(string(key), suffix) {
			toDelete = append(toDelete, cloneBytes(key))
		}
	}
	for _, key := range toDelete {
		tx.Delete(key)
	}
	return nil
}

func (s *BadgerStore) searchMemoryFTS(ctx context.Context, bucketID, query string) (map[string]float64, error) {
	tokens := TokenizeForQuery(query, FTSSearchOptions{Synonym: true})
	if len(tokens) == 0 {
		return nil, nil
	}

	termResults := make([]map[string]float64, 0, len(tokens))
	for _, token := range tokens {
		docScores, err := s.searchMemoryFTSTerm(ctx, bucketID, token)
		if err != nil {
			return nil, err
		}
		if len(docScores) > 0 {
			termResults = append(termResults, docScores)
		}
	}
	if len(termResults) == 0 {
		return nil, nil
	}

	totalDocs, err := s.memoryDocumentCount(ctx, bucketID)
	if err != nil {
		return nil, err
	}
	if totalDocs == 0 {
		totalDocs = 1
	}

	const k1 = 1.2
	const b = 0.75
	const avgDocLen = 10.0

	scores := make(map[string]float64)
	for _, docScores := range termResults {
		df := len(docScores)
		idf := 0.0
		if df > 0 {
			num := float64(totalDocs) - float64(df) + 0.5
			denom := float64(df) + 0.5
			idf = math.Log(num/denom + 1.0)
		}
		for memoryID, tf := range docScores {
			docLen := avgDocLen
			tfComponent := tf * (k1 + 1) / (tf + k1*(1-b+b*docLen/avgDocLen))
			scores[memoryID] += idf * tfComponent
		}
	}

	var maxScore float64
	for _, score := range scores {
		if score > maxScore {
			maxScore = score
		}
	}
	if maxScore > 0 {
		for memoryID, score := range scores {
			scores[memoryID] = score / maxScore
		}
	}
	return scores, nil
}

func (s *BadgerStore) searchMemoryFTSTerm(ctx context.Context, bucketID, token string) (map[string]float64, error) {
	isPrefix := strings.HasPrefix(token, "*:")
	searchTerm := strings.TrimPrefix(token, "*:")
	docScores := make(map[string]float64)

	err := s.View(func(tx KVTxn) error {
		var start []byte
		if isPrefix {
			start = []byte(memFTSPrefix)
		} else {
			start = []byte(fmt.Sprintf("%s%s:%s:", memFTSPrefix, searchTerm, bucketID))
		}
		it := tx.NewIterator(start)
		defer it.Close()
		bucketMarker := ":" + bucketID + ":"
		var count int
		for ; it.Valid(); it.Next() {
			if count%100 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			count++

			keyStr := string(it.Key())
			var memoryID string
			if isPrefix {
				rest := keyStr[len(memFTSPrefix):]
				idx := strings.Index(rest, bucketMarker)
				if idx < 0 {
					continue
				}
				term := rest[:idx]
				if !strings.HasPrefix(term, searchTerm) {
					continue
				}
				memoryID = rest[idx+len(bucketMarker):]
			} else {
				memoryID = keyStr[len(start):]
			}

			val := it.Value()
			if len(val) > 0 {
				docScores[memoryID] += float64(val[0])
			} else {
				docScores[memoryID]++
			}
		}
		return nil
	})
	return docScores, err
}

func (s *BadgerStore) memoryDocumentCount(ctx context.Context, bucketID string) (int, error) {
	prefix := []byte(fmt.Sprintf("%s%s:", memContPrefix, bucketID))
	var count int
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			if count%100 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			count++
		}
		return nil
	})
	return count, err
}

func (s *BadgerStore) memoryBucketID(memoryID string) (string, error) {
	var bucketID string
	err := s.View(func(tx KVTxn) error {
		var err error
		bucketID, err = extractBucketIDFromMemoryID(tx, memoryID)
		return err
	})
	return bucketID, err
}

func extractBucketIDFromMemoryID(tx KVTxn, memoryID string) (string, error) {
	idxKey := []byte(fmt.Sprintf(memIdxPrefix+"%s", memoryID))
	val, err := tx.Get(idxKey)
	if err != nil {
		return "", err
	}
	return string(val), nil
}

func memoryExpired(record *types.MemoryRecord) bool {
	if record.ExpiresAt == nil {
		return false
	}
	return record.ExpiresAt.Before(time.Now().UTC())
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

type memoryWeights struct {
	semantic   float64
	lexical    float64
	importance float64
	recency    float64
}

func memorySearchWeights(req types.MemorySearchRequest) memoryWeights {
	if req.SemanticWeight == 0 &&
		req.LexicalWeight == 0 &&
		req.ImportanceWeight == 0 &&
		req.RecencyWeight == 0 {
		return memoryWeights{
			semantic:   0.60,
			lexical:    0.25,
			importance: 0.10,
			recency:    0.05,
		}
	}
	return memoryWeights{
		semantic:   req.SemanticWeight,
		lexical:    req.LexicalWeight,
		importance: req.ImportanceWeight,
		recency:    req.RecencyWeight,
	}
}

func memoryRecencyHalfLife(req types.MemorySearchRequest) time.Duration {
	if req.RecencyHalfLife > 0 {
		return req.RecencyHalfLife
	}
	return 7 * 24 * time.Hour
}

func memoryRecencyScore(record *types.MemoryRecord, now time.Time, halfLife time.Duration) float64 {
	t := record.UpdatedAt
	if t.IsZero() {
		t = record.CreatedAt
	}
	if t.IsZero() {
		return 0
	}
	age := now.Sub(t)
	if age < 0 {
		age = 0
	}
	if halfLife <= 0 {
		halfLife = 7 * 24 * time.Hour
	}
	return 1 / (1 + age.Hours()/halfLife.Hours())
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return make(map[string]any)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ArchiveOptions controls ArchiveWeakMemories.
type ArchiveOptions struct {
	// StrengthThreshold: memories with Strength strictly below this are weak.
	StrengthThreshold float64
	// MaxIdle: memories idle longer than this (since last access/creation) are
	// considered candidates. Zero means any positive idle qualifies.
	MaxIdle time.Duration
}

// archivedRatioThreshold clamps an archive strength threshold into [0,1].
func archivedRatioThreshold(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

// TouchMemory atomically records a single access: increments AccessCount and
// refreshes LastAccessAt to now.
func (s *BadgerStore) TouchMemory(bucketID, memoryID string) error {
	_ = bucketID // bucket is derived from memoryID's index
	return s.Update(func(tx KVTxn) error {
		return touchMemoryTxn(tx, memoryID, time.Now())
	})
}

// TouchMemories atomically records access for many memories in one transaction.
func (s *BadgerStore) TouchMemories(memoryIDs []string) error {
	return s.Update(func(tx KVTxn) error {
		now := time.Now()
		for _, id := range memoryIDs {
			if err := touchMemoryTxn(tx, id, now); err != nil && err != ErrKVNotFound {
				return err
			}
		}
		return nil
	})
}

// touchMemoryTxn updates the access bookkeeping for a single memory inside an
// existing transaction.
func touchMemoryTxn(tx KVTxn, memoryID string, now time.Time) error {
	bucketID, err := extractBucketIDFromMemoryID(tx, memoryID)
	if err != nil {
		if err == ErrKVNotFound {
			return ErrKVNotFound
		}
		return err
	}
	memKey := []byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, memoryID))
	val, err := tx.Get(memKey)
	if err != nil {
		return err
	}
	var metadata map[string]any
	if err := json.Unmarshal(val, &metadata); err != nil {
		return err
	}
	if metadata == nil {
		metadata = make(map[string]any)
	}

	var count uint64
	if v, ok := metadata["access_count"]; ok {
		switch n := v.(type) {
		case float64:
			count = uint64(n)
		case int:
			count = uint64(n)
		case uint64:
			count = n
		}
	}
	count++
	metadata["access_count"] = count
	metadata["last_access_at"] = now.Format(time.RFC3339Nano)
	metadata["updated_at"] = now.Format(time.RFC3339Nano)

	b, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	return tx.Set(memKey, b)
}

// ArchiveWeakMemories scans a bucket and archives (or un-archives) memories that
// are simultaneously low-strength and long-idle. It returns the number of
// memories whose Archived flag changed. It is idempotent: re-running marks no
// additional memory unless their strength/idle state changed.
func (s *BadgerStore) ArchiveWeakMemories(bucketID string, opts ArchiveOptions) (int, error) {
	threshold := archivedRatioThreshold(opts.StrengthThreshold)
	memIDs, err := s.scanBucketMemoryIDs(bucketID)
	if err != nil {
		return 0, err
	}
	if len(memIDs) == 0 {
		return 0, nil
	}

	now := time.Now()

	var toChange []string
	for _, id := range memIDs {
		var rec *types.MemoryRecord
		err := s.View(func(tx KVTxn) error {
			var err error
			rec, err = s.loadMemory(tx, id)
			return err
		})
		if err != nil || rec == nil || memoryExpired(rec) {
			continue
		}
		if rec.Archived { // already archived
			continue
		}
		if rec.StrengthWith(now, s.getStrengthCfg()) >= threshold {
			continue // strong enough to keep
		}
		idle := now.Sub(rec.CreatedAt)
		if rec.LastAccessAt != nil {
			idle = now.Sub(*rec.LastAccessAt)
		}
		if opts.MaxIdle > 0 && idle < opts.MaxIdle {
			continue // not idle long enough
		}
		toChange = append(toChange, id)
	}
	if len(toChange) == 0 {
		return 0, nil
	}

	err = s.Update(func(tx KVTxn) error {
		for _, id := range toChange {
			if err := setMemoryArchivedTxn(tx, id, true); err != nil {
				return err
			}
		}
		return nil
	})
	return len(toChange), err
}

// setMemoryArchivedTxn sets a memory's Archived flag and persists it.
func setMemoryArchivedTxn(tx KVTxn, memoryID string, archived bool) error {
	bucketID, err := extractBucketIDFromMemoryID(tx, memoryID)
	if err != nil {
		return err
	}
	memKey := []byte(fmt.Sprintf("%s%s:%s", memPrefix, bucketID, memoryID))
	val, err := tx.Get(memKey)
	if err != nil {
		return err
	}
	var metadata map[string]any
	if err := json.Unmarshal(val, &metadata); err != nil {
		return err
	}
	if metadata == nil {
		metadata = make(map[string]any)
	}
	metadata["archived"] = archived
	metadata["updated_at"] = time.Now().Format(time.RFC3339Nano)
	b, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	return tx.Set(memKey, b)
}
