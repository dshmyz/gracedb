package store

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

type pair struct {
	embID string
	score float32
}

// Search performs vector similarity search, FTS, or hybrid RRF-fused search.
// Context from opts is checked during long-running flat scan iterations.
func (s *BadgerStore) Search(collectionName string, query []float32, opts types.SearchOptions) ([]types.ScoredEmbedding, error) {
	start := time.Now()

	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}
	collectionID := coll.ID

	useVector := opts.UseVectorSearch
	useText := opts.UseTextSearch

	// Default: use vector search if query vector is provided
	if !useVector && !useText {
		if len(query) > 0 {
			useVector = true
		}
	}

	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	if useVector && len(query) > 0 {
		if err := s.validateDim(embeddingDimKey(collectionID),
			embeddingModelKey(collectionID),
			[]byte(fmt.Sprintf("%s%s:", embVecPrefix, collectionID)),
			len(query), s.embedderModel()); err != nil {
			return nil, err
		}
	}

	// Candidate over-fetch for reranking: retrieve more candidates than TopK so
	// a reranker can promote items that initially ranked below the cutoff.
	fetchK := opts.TopK
	if opts.Reranker != nil && opts.RerankCandidates > 0 && (fetchK <= 0 || opts.RerankCandidates > fetchK) {
		fetchK = opts.RerankCandidates
	}
	retrievalOpts := opts
	retrievalOpts.TopK = fetchK

	var vectorResults []types.ScoredEmbedding
	var ftsResults []types.ScoredEmbedding

	if useVector && len(query) > 0 {
		vectorResults, err = s.vectorSearch(ctx, collectionID, query, retrievalOpts)
		if err != nil {
			return nil, err
		}
	}

	if useText && opts.QueryText != "" {
		ftsResults, err = s.SearchFTSWithContent(collectionID, opts.QueryText, fetchK)
		if err != nil {
			return nil, err
		}
	}

	var results []types.ScoredEmbedding
	switch {
	case !useVector || len(vectorResults) == 0:
		results = ftsResults
	case !useText || len(ftsResults) == 0:
		results = vectorResults
	default:
		results = rrfFusion(s, collectionID, vectorResults, ftsResults, fetchK)
	}

	if opts.Reranker != nil && len(results) > 0 {
		if cr, ok := opts.Reranker.(types.ContextReranker); ok {
			results, err = cr.RerankContext(ctx, opts.QueryText, results)
		} else {
			results, err = opts.Reranker.Rerank(opts.QueryText, results)
		}
		if err != nil {
			return nil, err
		}
	}
	if opts.TopK > 0 && len(results) > opts.TopK {
		results = results[:opts.TopK]
	}

	// Log slow queries.
	if s.config.SlowQueryThreshold > 0 {
		elapsed := time.Since(start)
		if elapsed >= s.config.SlowQueryThreshold {
			slog.Warn("slow search",
				"collection", collectionName,
				"elapsed", elapsed,
				"topK", opts.TopK,
			)
		}
	}

	return results, nil
}

// searchLoadedIndex runs a query against an already-loaded in-memory index
// while holding the store's read lock. The bool result is false when no usable
// index is resident, so the caller can fall back to lazy recovery or a scan.
func (s *BadgerStore) searchLoadedIndex(collectionID string, query []float32, topK int, hasFilter bool) ([]index.SearchResult, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx, ok := s.indexes[collectionID]
	if !ok || idx.Len() == 0 {
		return nil, false, nil
	}
	// When metadata/doc/ACL filters are active, request the full candidate
	// set so filtering does not drop valid matches that fall outside TopK
	// (filtering must happen before truncation to preserve recall).
	fetchK := topK
	if hasFilter {
		fetchK = idx.Len()
	}
	results, err := idx.Search(query, fetchK)
	if err != nil {
		return nil, true, err
	}
	return results, true, nil
}

// indexResultsToEmbeddings applies the score threshold and metadata/doc/ACL
// filters to raw index results, mirroring the flat-scan filter semantics.
func (s *BadgerStore) indexResultsToEmbeddings(collectionID string, results []index.SearchResult, opts types.SearchOptions, limit int) ([]types.ScoredEmbedding, error) {
	if len(results) == 0 {
		return nil, nil
	}
	pairs := make([]pair, 0, len(results))
	for _, r := range results {
		if r.Score < opts.Threshold {
			continue
		}
		pairs = append(pairs, pair{r.ID, r.Score})
	}
	if len(pairs) == 0 {
		return nil, nil
	}
	return s.filterAndLimit(collectionID, pairs, opts, limit)
}

// vectorSearch performs vector similarity search using in-memory index or flat scan.
// Respects ctx cancellation during flat scan iteration.
func (s *BadgerStore) vectorSearch(ctx context.Context, collectionID string, query []float32, opts types.SearchOptions) ([]types.ScoredEmbedding, error) {
	hasFilter := opts.DocID != "" || len(opts.ACL) > 0 || len(opts.MetadataFilter) > 0 || len(opts.MetadataExists) > 0

	// Number of results to keep after filtering. TopK <= 0 means "no limit".
	limit := opts.TopK

	// Try in-memory index first.
	if results, used, err := s.searchLoadedIndex(collectionID, query, opts.TopK, hasFilter); err != nil {
		return nil, err
	} else if used {
		return s.indexResultsToEmbeddings(collectionID, results, opts, limit)
	}

	// Lazy index recovery: if no usable in-memory index is present (e.g. the
	// caller never called LoadIndex after opening the DB), build it on the fly
	// from the stored snapshot or directly from vectors before falling back to
	// a full scan. This removes the performance trap of accidentally searching
	// a cold collection. The index is kept in memory for subsequent searches.
	if s.maybeLoadIndex(collectionID) {
		if results, used, err := s.searchLoadedIndex(collectionID, query, opts.TopK, hasFilter); err != nil {
			return nil, err
		} else if used {
			return s.indexResultsToEmbeddings(collectionID, results, opts, limit)
		}
	}

	// Fallback: flat scan from Badger.
	vectors, err := s.ReadVectors(collectionID)
	if err != nil {
		return nil, err
	}
	if len(vectors) == 0 {
		return nil, nil
	}

	pairs := make([]pair, 0, len(vectors))
	for embID, vec := range vectors {
		// Check context cancellation periodically during flat scan.
		if len(pairs)%100 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		// Skip vectors whose dimension does not match the query (e.g. leftover
		// legacy data), so they cannot score 0 and pollute results.
		if len(vec) != len(query) {
			continue
		}

		score := CosineSimilarity(query, vec)
		if score >= opts.Threshold {
			pairs = append(pairs, pair{embID, score})
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].score > pairs[j].score
	})

	// Load metadata in a single transaction, apply filters BEFORE truncating
	// to TopK so valid matches beyond TopK survive, and attach the raw vector
	// for downstream embedding access.
	meta, err := s.batchLoadEmbeddings(collectionID, pairs)
	if err != nil {
		return nil, err
	}
	results := make([]types.ScoredEmbedding, 0, len(pairs))
	for _, p := range pairs {
		emb, ok := meta[p.embID]
		if !ok {
			continue
		}
		if !matchesFilter(emb, opts) {
			continue
		}
		emb.Vector = vectors[p.embID]
		results = append(results, types.ScoredEmbedding{
			Embedding: *emb,
			Score:     p.score,
		})
		if limit > 0 && len(results) >= limit {
			break
		}
	}
	return results, nil
}

// matchesFilter reports whether an embedding satisfies the DocID, ACL, and
// metadata filters in opts. Returns true when no filters are set.
func matchesFilter(emb *types.Embedding, opts types.SearchOptions) bool {
	if opts.DocID != "" && emb.DocID != opts.DocID {
		return false
	}
	if len(opts.ACL) > 0 && !hasACLMatch(emb.ACL, opts.ACL) {
		return false
	}
	if (len(opts.MetadataFilter) > 0 || len(opts.MetadataExists) > 0) && !hasMetadataMatch(emb.Metadata, opts.MetadataFilter, opts.MetadataExists) {
		return false
	}
	return true
}

// filterAndLimit applies the filters to the given score-sorted candidates and
// returns up to limit results. Candidates are already ordered by descending
// score, so filtering then truncating preserves recall.
func (s *BadgerStore) filterAndLimit(collectionID string, pairs []pair, opts types.SearchOptions, limit int) ([]types.ScoredEmbedding, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	meta, err := s.batchLoadEmbeddings(collectionID, pairs)
	if err != nil {
		return nil, err
	}
	results := make([]types.ScoredEmbedding, 0, len(pairs))
	for _, p := range pairs {
		emb, ok := meta[p.embID]
		if !ok {
			continue
		}
		if !matchesFilter(emb, opts) {
			continue
		}
		results = append(results, types.ScoredEmbedding{
			Embedding: *emb,
			Score:     p.score,
		})
		if limit > 0 && len(results) >= limit {
			break
		}
	}
	return results, nil
}

// batchLoadEmbeddings loads multiple embeddings in a single DB transaction.
func (s *BadgerStore) batchLoadEmbeddings(collectionID string, pairs []pair) (map[string]*types.Embedding, error) {
	meta := make(map[string]*types.Embedding)
	err := s.View(func(tx KVTxn) error {
		for _, p := range pairs {
			val, err := tx.Get([]byte(fmt.Sprintf("%s%s:%s", embPrefix, collectionID, p.embID)))
			if err != nil {
				continue
			}
			emb := &types.Embedding{}
			if err := unmarshal(val, emb); err != nil {
				continue
			}
			meta[p.embID] = emb
		}
		return nil
	})
	return meta, err
}

func hasACLMatch(embACL, filterACL []string) bool {
	if len(embACL) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(embACL))
	for _, a := range embACL {
		set[a] = struct{}{}
	}
	for _, a := range filterACL {
		if _, ok := set[a]; ok {
			return true
		}
	}
	return false
}

func hasMetadataMatch(meta map[string]string, filter map[string]string, exists []string) bool {
	for k, v := range filter {
		if meta[k] != v {
			return false
		}
	}
	for _, k := range exists {
		if _, ok := meta[k]; !ok {
			return false
		}
	}
	return true
}

// rrfFusion combines vector and FTS results using Reciprocal Rank Fusion.
func rrfFusion(s *BadgerStore, collectionID string, vectorResults, ftsResults []types.ScoredEmbedding, topK int) []types.ScoredEmbedding {
	const k = 60.0

	scores := make(map[string]float32)
	order := make([]string, 0)
	seen := make(map[string]bool)

	for i, r := range vectorResults {
		score := float32(1.0 / (k + float64(i+1)))
		if _, ok := scores[r.ID]; ok {
			scores[r.ID] += score
		} else {
			scores[r.ID] = score
			order = append(order, r.ID)
			seen[r.ID] = true
		}
	}

	for i, r := range ftsResults {
		score := float32(1.0 / (k + float64(i+1)))
		if _, ok := scores[r.ID]; ok {
			scores[r.ID] += score
		} else {
			scores[r.ID] = score
			if !seen[r.ID] {
				order = append(order, r.ID)
				seen[r.ID] = true
			}
		}
	}

	sort.Slice(order, func(i, j int) bool {
		if scores[order[i]] != scores[order[j]] {
			return scores[order[i]] > scores[order[j]]
		}
		return order[i] < order[j]
	})

	if topK > 0 && len(order) > topK {
		order = order[:topK]
	}

	var results []types.ScoredEmbedding
	for _, id := range order {
		var found bool
		// Try to get from existing results first
		for _, r := range vectorResults {
			if r.ID == id {
				r.Score = scores[id]
				results = append(results, r)
				found = true
				break
			}
		}
		if found {
			continue
		}
		for _, r := range ftsResults {
			if r.ID == id {
				r.Score = scores[id]
				results = append(results, r)
				found = true
				break
			}
		}
		if found {
			continue
		}
		// Fallback: fetch from store
		emb, err := s.GetEmbedding(collectionID, id, false)
		if err == nil {
			results = append(results, types.ScoredEmbedding{
				Embedding: *emb,
				Score:     scores[id],
			})
		}
	}
	return results
}

// maybeLoadIndex attempts to populate an in-memory vector index for a
// collection ID if one is not already loaded. It resolves the collection name
// from the ID, so callers working with a collectionID can trigger the same
// snapshot-or-rebuild recovery as LoadIndex without holding the name. It
// returns true if a usable index became available; false when there is nothing
// to load (no collection / no vectors) or the load failed (in which case the
// caller should fall back to a flat scan).
func (s *BadgerStore) maybeLoadIndex(collectionID string) bool {
	s.mu.RLock()
	_, ok := s.indexes[collectionID]
	s.mu.RUnlock()
	if ok {
		return true
	}

	coll, err := s.GetCollectionByID(collectionID)
	if err != nil {
		return false
	}
	// LoadIndex takes a collection name; failures here are non-fatal because a
	// flat scan remains the safe fallback.
	if err := s.LoadIndex(coll.Name); err != nil {
		return false
	}

	s.mu.RLock()
	idx, ok := s.indexes[collectionID]
	s.mu.RUnlock()
	return ok && idx != nil && idx.Len() > 0
}

// LoadIndex builds an in-memory index for a collection, loading from snapshot or rebuilding.
func (s *BadgerStore) LoadIndex(collectionName string) error {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return err
	}

	idx := s.newIndex()
	if idx == nil {
		return nil
	}

	dim, err := s.collectionDim(coll.ID)
	if err != nil {
		return err
	}

	// Try loading snapshot from Badger, but only when its recorded dimension
	// matches the collection's current dimension. Snapshots without dimension
	// metadata (written by older versions) are treated as untrusted.
	ivfClusters, ivfProbe, ivfIterations := s.ivfParams()
	hnswM, hnswEfConstruction, hnswEfSearch := s.hnswParams()
	if data, err := s.loadIndexSnapshot(coll.ID); err == nil && len(data) > 0 {
		snapDim, dimErr := s.loadIndexSnapshotDim(coll.ID)
		if dimErr == nil && snapDim > 0 && snapDim == dim && idx.Unmarshal(data) == nil &&
			index.MatchIVFParams(idx, ivfClusters, ivfProbe, ivfIterations) &&
			index.MatchHNSWParams(idx, hnswM, hnswEfConstruction, hnswEfSearch) {
			ensureTrainedIndex(idx)
			s.mu.Lock()
			s.indexes[coll.ID] = idx
			s.mu.Unlock()
			return nil
		}
		// Stale or corrupt snapshot (dimension or IVF parameters changed):
		// remove it so a cold load does not retry, and rebuild with a fresh index.
		_ = s.deleteIndexSnapshot(coll.ID)
		idx = s.newIndex()
	}

	// Rebuild from stored vectors while holding the write lock so concurrent
	// upserts cannot slip in between reading the vectors and publishing the
	// index. Skip vectors whose dimension does not match the collection's
	// (e.g. leftover legacy/mixed data).
	s.mu.Lock()
	defer s.mu.Unlock()
	vectors, err := s.ReadVectors(coll.ID)
	if err != nil {
		return err
	}
	for embID, vec := range vectors {
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, embID)
	}
	ensureTrainedIndex(idx)
	s.indexes[coll.ID] = idx
	return nil
}

// SaveIndex persists an in-memory index snapshot to Badger.
func (s *BadgerStore) SaveIndex(collectionName string) error {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return err
	}

	s.mu.RLock()
	idx, ok := s.indexes[coll.ID]
	if !ok {
		s.mu.RUnlock()
		return nil
	}
	data, err := idx.Marshal()
	s.mu.RUnlock()
	if err != nil {
		return err
	}

	dim, err := s.collectionDim(coll.ID)
	if err != nil {
		return err
	}

	return s.Update(func(tx KVTxn) error {
		if err := tx.Set([]byte(idxSnapshotPrefix+coll.ID), data); err != nil {
			return err
		}
		return tx.Set(idxSnapshotDimKey(coll.ID), encodeDim(dim))
	})
}

// RebuildVectorIndex drops the in-memory vector index for a collection and
// rebuilds it from all stored vectors. Useful after restoring from backup or
// recovering from index corruption.
func (s *BadgerStore) RebuildVectorIndex(collectionName string) error {
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return err
	}

	dim, err := s.collectionDim(coll.ID)
	if err != nil {
		return err
	}

	// Drop any persisted snapshot so a stale snapshot cannot resurrect old
	// vectors on the next cold load.
	if err := s.deleteIndexSnapshot(coll.ID); err != nil {
		return err
	}

	idx := s.newIndex()
	if idx == nil {
		s.mu.Lock()
		delete(s.indexes, coll.ID)
		s.mu.Unlock()
		return nil
	}

	// Reload all vectors while holding the write lock so concurrent upserts
	// cannot slip in between reading the vectors and publishing the index.
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.indexes, coll.ID)

	vectors, err := s.ReadVectors(coll.ID)
	if err != nil {
		return err
	}

	indexed := 0
	for embID, vec := range vectors {
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, embID)
		indexed++
	}
	ensureTrainedIndex(idx)

	s.indexes[coll.ID] = idx

	slog.Info("vector index rebuilt",
		"collection", collectionName,
		"vectors", indexed,
	)
	return nil
}

func (s *BadgerStore) newIndex() index.Index {
	// Multi-index mode: combine multiple index types.
	if len(s.idxTypes) > 1 {
		indexes := make([]index.Index, len(s.idxTypes))
		for i, t := range s.idxTypes {
			indexes[i] = s.makeIndex(t)
		}
		return index.NewMultiIndex(indexes, nil)
	}
	return s.makeIndex(s.idxType)
}

// ensureTrainedIndex trains indexes that require a training pass (IVF and any
// IVF nested inside MultiIndex). Small collections that cannot be trained yet
// keep using the index's exact-scan fallback.
func ensureTrainedIndex(idx index.Index) {
	if idx == nil {
		return
	}
	t, ok := idx.(interface{ EnsureTrained() error })
	if !ok {
		return
	}
	if err := t.EnsureTrained(); err != nil {
		slog.Debug("vector index left untrained; search falls back to exact scan", "err", err)
	}
}

const (
	defaultIVFClusters   = 10
	defaultIVFProbe      = 3
	defaultIVFIterations = 10

	defaultHNSWM              = 16
	defaultHNSWEfConstruction = 64
	defaultHNSWEfSearch       = 50
)

// validateHNSWConfig checks HNSW parameters: nil or zero fields use defaults;
// negative values are invalid.
func validateHNSWConfig(cfg *types.HNSWConfig) error {
	if cfg == nil {
		return nil
	}
	if cfg.M < 0 || cfg.EfConstruction < 0 || cfg.EfSearch < 0 {
		return fmt.Errorf("%w: invalid HNSW config: M=%d efConstruction=%d efSearch=%d (must be >= 0; 0 uses defaults %d/%d/%d)",
			types.ErrInvalidConfig, cfg.M, cfg.EfConstruction, cfg.EfSearch,
			defaultHNSWM, defaultHNSWEfConstruction, defaultHNSWEfSearch)
	}
	return nil
}

func (s *BadgerStore) hnswParams() (m, efConstruction, efSearch int) {
	m, efConstruction, efSearch = defaultHNSWM, defaultHNSWEfConstruction, defaultHNSWEfSearch
	if cfg := s.config.HNSWConfig; cfg != nil {
		if cfg.M > 0 {
			m = cfg.M
		}
		if cfg.EfConstruction > 0 {
			efConstruction = cfg.EfConstruction
		}
		if cfg.EfSearch > 0 {
			efSearch = cfg.EfSearch
		}
	}
	return m, efConstruction, efSearch
}

// validateIVFConfig checks IVF parameters; nil config means defaults.
func validateIVFConfig(cfg *types.IVFConfig) error {
	if cfg == nil {
		return nil
	}
	if cfg.Iterations < 0 {
		return fmt.Errorf("%w: invalid IVF config: iterations=%d (must be >= 0; 0 uses default %d)",
			types.ErrInvalidConfig, cfg.Iterations, defaultIVFIterations)
	}
	if cfg.NClusters < 1 || cfg.NProbe < 1 || cfg.NProbe > cfg.NClusters {
		return fmt.Errorf("%w: invalid IVF config: clusters=%d nprobe=%d (require clusters >= 1 and 1 <= nprobe <= clusters)",
			types.ErrInvalidConfig, cfg.NClusters, cfg.NProbe)
	}
	return nil
}

func (s *BadgerStore) ivfParams() (nclusters, nprobe, iterations int) {
	if cfg := s.config.IVFConfig; cfg != nil && cfg.NClusters >= 1 && cfg.NProbe >= 1 {
		iter := cfg.Iterations
		if iter <= 0 {
			iter = defaultIVFIterations
		}
		return cfg.NClusters, cfg.NProbe, iter
	}
	return defaultIVFClusters, defaultIVFProbe, defaultIVFIterations
}

func (s *BadgerStore) makeIndex(idxType string) index.Index {
	switch idxType {
	case "hnsw":
		m, efConstruction, efSearch := s.hnswParams()
		return index.NewHNSW(m, efConstruction, efSearch)
	case "ivf":
		nclusters, nprobe, iterations := s.ivfParams()
		ivf := index.NewIVFIndex(nclusters, nprobe)
		ivf.SetMaxIterations(iterations)
		return ivf
	case "lsh":
		return index.NewLSHIndex(16, 4)
	default:
		return index.NewFlat()
	}
}

const idxSnapshotPrefix = "idx:snapshot:"

// idxSnapshotDimPrefix stores the vector dimension alongside an index snapshot
// so stale snapshots (e.g. from a previous model dimension) can be detected and
// discarded on load.
const idxSnapshotDimPrefix = "idx:snapshot:dim:"

func idxSnapshotDimKey(collectionID string) []byte {
	return []byte(idxSnapshotDimPrefix + collectionID)
}

func (s *BadgerStore) loadIndexSnapshotDim(collectionID string) (int, error) {
	var dim int
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get(idxSnapshotDimKey(collectionID))
		if err != nil {
			return err
		}
		dim = decodeDim(val)
		return nil
	})
	return dim, err
}

func (s *BadgerStore) deleteIndexSnapshot(collectionID string) error {
	return s.Update(func(tx KVTxn) error {
		if err := tx.Delete([]byte(idxSnapshotPrefix + collectionID)); err != nil {
			return err
		}
		return tx.Delete(idxSnapshotDimKey(collectionID))
	})
}

func (s *BadgerStore) loadIndexSnapshot(collectionID string) ([]byte, error) {
	var data []byte
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get([]byte(idxSnapshotPrefix + collectionID))
		if err != nil {
			return err
		}
		data = val
		return nil
	})
	return data, err
}

// DeleteBatch deletes multiple embeddings by ID, including FTS index entries.
func (s *BadgerStore) DeleteBatch(collectionID string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Remove from in-memory index.
	if idx, ok := s.indexes[collectionID]; ok {
		for _, id := range ids {
			idx.RemoveVector(id)
		}
	}

	return s.Update(func(tx KVTxn) error {
		for _, id := range ids {
			keys := [][]byte{
				[]byte(embPrefix + collectionID + ":" + id),
				[]byte(embVecPrefix + collectionID + ":" + id),
				[]byte(embContPrefix + collectionID + ":" + id),
			}
			for _, k := range keys {
				tx.Delete(k)
			}
			// Clean FTS entries within the same transaction.
			if err := deleteFTSEntries(tx, collectionID, id); err != nil {
				return err
			}
		}
		return clearCollectionDimIfEmptyTxn(tx, collectionID)
	})
}
