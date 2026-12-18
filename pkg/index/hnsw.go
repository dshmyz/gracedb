package index

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"io"
	"math"
	"math/rand"
	"sort"
)

// HNSW is a simplified Hierarchical Navigable Small World index.
type HNSW struct {
	m              int
	efConstruction int
	efSearch       int
	maxLevel       int
	// level -> list of node IDs
	layers map[int][]string
	// id -> vector
	vectors map[string][]float32
	// id -> max level for this node
	nodeLevels map[string]int
	// level -> src -> dst -> score (neighbors)
	neighbors map[int]map[string]map[string]float32
	enter     string
	rng       *rand.Rand
}

// NewHNSW creates a new HNSW index with given parameters.
func NewHNSW(m, efConstruction, efSearch int) *HNSW {
	return &HNSW{
		m:              m,
		efConstruction: efConstruction,
		efSearch:       efSearch,
		layers:         make(map[int][]string),
		vectors:        make(map[string][]float32),
		nodeLevels:     make(map[string]int),
		neighbors:      make(map[int]map[string]map[string]float32),
		rng:            rand.New(rand.NewSource(42)),
	}
}

func (h *HNSW) randomLevel() int {
	level := 0
	for float64(h.rng.Float32()) < math.Pow(math.E, -1.0/float64(h.m)) {
		level++
	}
	return level
}

// Insert adds a single vector to the index.
func (h *HNSW) Insert(vector []float32, id string) {
	h.InsertBatch([][]float32{vector}, []string{id})
}

// InsertBatch adds multiple vectors to the index.
func (h *HNSW) InsertBatch(vectors [][]float32, ids []string) {
	for i, vec := range vectors {
		id := ids[i]
		h.vectors[id] = vec
		level := h.randomLevel()
		h.nodeLevels[id] = level
		for l := 0; l <= level; l++ {
			h.layers[l] = append(h.layers[l], id)
		}

		if h.enter == "" {
			h.enter = id
			if level > h.maxLevel {
				h.maxLevel = level
			}
			continue
		}

		ep := h.enter
		queryScore := func(nid string) float32 { return h.similarity(id, nid) }
		// Greedily descend layers above the new node's level to find an entry point.
		for l := h.maxLevel; l > level; l-- {
			ep = h.greedyClosest(ep, l, queryScore)
		}

		top := level
		if top > h.maxLevel {
			top = h.maxLevel
		}
		for l := top; l >= 0; l-- {
			candidates := h.searchLayerFrom(ep, l, h.efConstruction, queryScore)
			kept := h.selectNeighbors(candidates, h.m)
			if h.neighbors[l] == nil {
				h.neighbors[l] = make(map[string]map[string]float32)
			}
			if h.neighbors[l][id] == nil {
				h.neighbors[l][id] = make(map[string]float32)
			}
			for nid, score := range kept {
				h.neighbors[l][id][nid] = score
				if h.neighbors[l][nid] == nil {
					h.neighbors[l][nid] = make(map[string]float32)
				}
				h.neighbors[l][nid][id] = score
			}
			h.pruneNeighbors(l, id)
			for nid := range kept {
				h.pruneNeighbors(l, nid)
			}
			if len(kept) > 0 {
				bestID := ""
				bestScore := float32(-math.MaxFloat32)
				for nid, sc := range kept {
					if sc > bestScore || (sc == bestScore && (bestID == "" || nid < bestID)) {
						bestID, bestScore = nid, sc
					}
				}
				ep = bestID
			}
		}

		if level > h.maxLevel {
			h.maxLevel = level
			h.enter = id
		}
	}
}

type hnswEntry struct {
	id    string
	score float32
}

func hnswBetter(a, b hnswEntry) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	return a.id < b.id
}

// greedyClosest moves to the highest-scoring neighbor at layer until no
// neighbor improves the score, returning the best node found.
func (h *HNSW) greedyClosest(start string, layer int, score func(string) float32) string {
	if _, ok := h.vectors[start]; !ok {
		return start
	}
	current := start
	currentScore := score(current)
	for {
		best := current
		bestScore := currentScore
		for nid := range h.neighborsForLayer(current, layer) {
			if _, ok := h.vectors[nid]; !ok {
				continue
			}
			s := score(nid)
			if s > bestScore || (s == bestScore && nid < best) {
				best, bestScore = nid, s
			}
		}
		if best == current {
			return current
		}
		current, currentScore = best, bestScore
	}
}

// searchLayerFrom performs beam search on one HNSW layer starting at start,
// keeping the best ef candidates. Neighbor iteration is sorted by ID so graph
// construction stays deterministic for a given insertion order.
func (h *HNSW) searchLayerFrom(start string, layer, ef int, score func(string) float32) map[string]float32 {
	if start == "" {
		return nil
	}
	if _, ok := h.vectors[start]; !ok {
		return nil
	}
	if ef < 1 {
		ef = 1
	}
	visited := map[string]bool{start: true}
	startScore := score(start)
	candidates := []hnswEntry{{start, startScore}}
	results := []hnswEntry{{start, startScore}}

	for len(candidates) > 0 {
		bestIdx := 0
		for i := 1; i < len(candidates); i++ {
			if hnswBetter(candidates[i], candidates[bestIdx]) {
				bestIdx = i
			}
		}
		c := candidates[bestIdx]
		candidates = append(candidates[:bestIdx], candidates[bestIdx+1:]...)
		if len(results) >= ef && hnswBetter(results[len(results)-1], c) {
			break
		}

		nbrs := h.neighborsForLayer(c.id, layer)
		nids := make([]string, 0, len(nbrs))
		for nid := range nbrs {
			if _, ok := h.vectors[nid]; ok {
				nids = append(nids, nid)
			}
		}
		sort.Strings(nids)
		for _, nid := range nids {
			if visited[nid] {
				continue
			}
			visited[nid] = true
			e := hnswEntry{nid, score(nid)}
			if len(results) >= ef && !hnswBetter(e, results[len(results)-1]) {
				continue
			}
			candidates = append(candidates, e)
			results = append(results, e)
			sort.Slice(results, func(i, j int) bool { return hnswBetter(results[i], results[j]) })
			if len(results) > ef {
				results = results[:ef]
			}
		}
	}

	out := make(map[string]float32, len(results))
	for _, e := range results {
		out[e.id] = e.score
	}
	return out
}

func (h *HNSW) pruneNeighbors(layer int, id string) {
	if h.neighbors[layer] == nil {
		return
	}
	nbrs := h.neighbors[layer][id]
	if len(nbrs) <= h.m {
		return
	}
	h.neighbors[layer][id] = h.selectNeighbors(nbrs, h.m)
}

func (h *HNSW) neighborsForLayer(id string, layer int) map[string]float32 {
	if nbrs, ok := h.neighbors[layer]; ok {
		if m, ok := nbrs[id]; ok {
			return m
		}
	}
	return nil
}

func (h *HNSW) similarity(aID, bID string) float32 {
	a, okA := h.vectors[aID]
	b, okB := h.vectors[bID]
	if !okA || !okB {
		return 0
	}
	return h.similarityVec(a, b)
}

func (h *HNSW) selectNeighbors(candidates map[string]float32, m int) map[string]float32 {
	type pair struct {
		id    string
		score float32
	}
	pairs := make([]pair, 0, len(candidates))
	for id, score := range candidates {
		pairs = append(pairs, pair{id, score})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score != pairs[j].score {
			return pairs[i].score > pairs[j].score
		}
		return pairs[i].id < pairs[j].id
	})
	if len(pairs) > m {
		pairs = pairs[:m]
	}
	result := make(map[string]float32, len(pairs))
	for _, p := range pairs {
		result[p.id] = p.score
	}
	return result
}

// hnswExactScanThreshold is the collection size below which HNSW skips its
// approximate greedy search and returns exact results via a linear scan. On
// such small graphs the hierarchical navigable structure is too sparse for the
// greedy descent to reliably find the true k-NN (it can even miss a query
// vector stored verbatim), so brute force is both correct and cheaper.
const hnswExactScanThreshold = 64

// MatchHNSWParams reports whether every HNSW index contained in idx (including
// those nested inside a MultiIndex) uses the given M/EfConstruction/EfSearch.
// Non-HNSW indexes always match.
func MatchHNSWParams(idx Index, m, efConstruction, efSearch int) bool {
	switch v := idx.(type) {
	case *HNSW:
		return v.m == m && v.efConstruction == efConstruction && v.efSearch == efSearch
	case *MultiIndex:
		for _, sub := range v.indexes {
			if !MatchHNSWParams(sub, m, efConstruction, efSearch) {
				return false
			}
		}
	}
	return true
}

// Search queries the index for the topK nearest neighbors.
func (h *HNSW) Search(query []float32, topK int) ([]SearchResult, error) {
	if h.enter == "" || len(h.vectors) == 0 || topK <= 0 {
		return nil, nil
	}

	// Exact fallback for small collections (see hnswExactScanThreshold).
	if len(h.vectors) < hnswExactScanThreshold {
		return h.exactScan(query, topK), nil
	}

	score := func(nid string) float32 {
		v, ok := h.vectors[nid]
		if !ok {
			return 0
		}
		return h.similarityVec(query, v)
	}

	current := h.enter
	if _, ok := h.vectors[current]; !ok {
		current = ""
		for id := range h.vectors {
			if current == "" || id < current {
				current = id
			}
		}
		if current == "" {
			return nil, nil
		}
	}
	for l := h.maxLevel; l > 0; l-- {
		current = h.greedyClosest(current, l, score)
	}

	ef := h.efSearch
	if topK > ef {
		// Standard HNSW: candidates explored must be at least topK, otherwise
		// filtered searches requesting the full candidate set silently lose
		// results beyond efSearch.
		ef = topK
	}
	candidates := h.searchLayerFrom(current, 0, ef, score)
	pairs := make([]hnswEntry, 0, len(candidates))
	for id, sc := range candidates {
		if _, ok := h.vectors[id]; ok {
			pairs = append(pairs, hnswEntry{id, sc})
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return hnswBetter(pairs[i], pairs[j]) })
	if len(pairs) > topK {
		pairs = pairs[:topK]
	}

	results := make([]SearchResult, len(pairs))
	for i, p := range pairs {
		results[i] = SearchResult{ID: p.id, Score: p.score}
	}
	return results, nil
}

// exactScan returns the topK nearest vectors to query by scoring every stored
// vector — the deterministic brute-force counterpart used below
// hnswExactScanThreshold where the approximate graph is not reliable.
func (h *HNSW) exactScan(query []float32, topK int) []SearchResult {
	type pair struct {
		id    string
		score float32
	}
	pairs := make([]pair, 0, len(h.vectors))
	for id, vec := range h.vectors {
		pairs = append(pairs, pair{id, h.similarityVec(query, vec)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].score > pairs[j].score
	})
	if len(pairs) > topK {
		pairs = pairs[:topK]
	}
	results := make([]SearchResult, len(pairs))
	for i, p := range pairs {
		results[i] = SearchResult{ID: p.id, Score: p.score}
	}
	return results
}

func (h *HNSW) searchLayerVec(query []float32, start string, ef int) map[string]float32 {
	return h.searchLayerFrom(start, 0, ef, func(nid string) float32 {
		v, ok := h.vectors[nid]
		if !ok {
			return 0
		}
		return h.similarityVec(query, v)
	})
}

func (h *HNSW) similarityVec(a, b []float32) float32 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float32
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (float32(math.Sqrt(float64(normA))) * float32(math.Sqrt(float64(normB))))
}

// Len returns the number of vectors in the index.
func (h *HNSW) Len() int {
	return len(h.vectors)
}

// SerializableHNSW is the gob-serializable form.
type SerializableHNSW struct {
	M              int
	EfConstruction int
	EfSearch       int
	MaxLevel       int
	Layers         map[int][]string
	Vectors        map[string][]float32
	NodeLevels     map[string]int
	Neighbors      map[int]map[string]map[string]float32
	Enter          string
}

// Save serializes the HNSW index.
func (h *HNSW) Save(w io.Writer) error {
	s := SerializableHNSW{
		M:              h.m,
		EfConstruction: h.efConstruction,
		EfSearch:       h.efSearch,
		MaxLevel:       h.maxLevel,
		Layers:         h.layers,
		Vectors:        h.vectors,
		NodeLevels:     h.nodeLevels,
		Neighbors:      h.neighbors,
		Enter:          h.enter,
	}
	enc := gob.NewEncoder(w)
	return enc.Encode(s)
}

// Load deserializes the HNSW index.
func (h *HNSW) Load(r io.Reader) error {
	var s SerializableHNSW
	dec := gob.NewDecoder(r)
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("hnsw load: %w", err)
	}
	h.m = s.M
	h.efConstruction = s.EfConstruction
	h.efSearch = s.EfSearch
	h.maxLevel = s.MaxLevel
	h.layers = s.Layers
	h.vectors = s.Vectors
	h.nodeLevels = s.NodeLevels
	h.neighbors = s.Neighbors
	h.enter = s.Enter
	h.rng = rand.New(rand.NewSource(42))
	return nil
}

func init() {
	gob.Register(map[string]float32(nil))
	gob.Register(map[string]map[string]float32(nil))
	gob.Register(map[int]map[string]map[string]float32(nil))
	gob.Register(map[int][]string(nil))
}

// RemoveVector removes a vector from the index.
func (h *HNSW) RemoveVector(id string) {
	delete(h.vectors, id)
	delete(h.nodeLevels, id)
	for l := range h.layers {
		for i, nid := range h.layers[l] {
			if nid == id {
				h.layers[l] = append(h.layers[l][:i], h.layers[l][i+1:]...)
				break
			}
		}
	}
	for l, nbrs := range h.neighbors {
		delete(nbrs, id)
		for nid := range nbrs {
			delete(nbrs[nid], id)
		}
		if len(nbrs) == 0 {
			delete(h.neighbors, l)
		}
	}
	if h.enter == id {
		h.enter = ""
		for _, id2 := range h.layers[0] {
			if _, ok := h.vectors[id2]; ok {
				h.enter = id2
				break
			}
		}
	}
}

// Marshal serializes the index to a byte slice.
func (h *HNSW) Marshal() ([]byte, error) {
	var buf bytes.Buffer
	if err := h.Save(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Unmarshal restores the index from a byte slice.
func (h *HNSW) Unmarshal(data []byte) error {
	buf := bytes.NewReader(data)
	return h.Load(buf)
}
