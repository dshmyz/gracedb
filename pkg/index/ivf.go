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

// IVFIndex is an Inverted File Index for vectors.
// Vectors are partitioned into clusters, and search is performed
// only in the nearest nprobe clusters.
type IVFIndex struct {
	nclusters int
	nprobe    int
	centroids [][]float32      // cluster centroids
	clusters  map[int][]string // cluster_id -> vector IDs
	vectors   map[string][]float32
	rng       *rand.Rand
}

// NewIVFIndex creates a new IVF index.
func NewIVFIndex(nclusters, nprobe int) *IVFIndex {
	return &IVFIndex{
		nclusters: nclusters,
		nprobe:    nprobe,
		clusters:  make(map[int][]string),
		vectors:   make(map[string][]float32),
		rng:       rand.New(rand.NewSource(42)),
	}
}

// Insert adds a single vector.
func (ivf *IVFIndex) Insert(vector []float32, id string) {
	ivf.vectors[id] = vector
	clusterID := ivf.assignCluster(vector)
	ivf.clusters[clusterID] = append(ivf.clusters[clusterID], id)
}

// InsertBatch adds multiple vectors.
func (ivf *IVFIndex) InsertBatch(vectors [][]float32, ids []string) {
	for i, vec := range vectors {
		ivf.Insert(vec, ids[i])
	}
}

// Search finds the topK nearest neighbors.
func (ivf *IVFIndex) Search(query []float32, topK int) ([]SearchResult, error) {
	if len(ivf.vectors) == 0 {
		return nil, nil
	}
	// Untrained index (e.g. fewer vectors than clusters, or before automatic
	// training ran): fall back to an exact linear scan over all vectors.
	if len(ivf.centroids) == 0 {
		return ivf.exactScan(query, topK), nil
	}

	// Find nearest clusters.
	nearestClusters := ivf.nearestCentroids(query, ivf.nprobe)

	type pair struct {
		id    string
		score float32
	}
	var pairs []pair

	for _, cID := range nearestClusters {
		for _, vecID := range ivf.clusters[cID] {
			vec := ivf.vectors[vecID]
			score := cosineSimilarity(query, vec)
			pairs = append(pairs, pair{vecID, score})
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score != pairs[j].score {
			return pairs[i].score > pairs[j].score
		}
		return pairs[i].id < pairs[j].id
	})
	if len(pairs) > topK {
		pairs = pairs[:topK]
	}

	results := make([]SearchResult, len(pairs))
	for i, p := range pairs {
		results[i] = SearchResult{ID: p.id, Score: p.score}
	}
	return results, nil
}

// EnsureTrained trains the index when it has not been trained yet. Calling it
// on an already-trained index is a no-op, so persisted centroids are not
// recomputed on snapshot load.
func (ivf *IVFIndex) EnsureTrained() error {
	if len(ivf.centroids) > 0 {
		return nil
	}
	return ivf.Train()
}

func (ivf *IVFIndex) exactScan(query []float32, topK int) []SearchResult {
	type pair struct {
		id    string
		score float32
	}
	pairs := make([]pair, 0, len(ivf.vectors))
	for id, vec := range ivf.vectors {
		pairs = append(pairs, pair{id, cosineSimilarity(query, vec)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score != pairs[j].score {
			return pairs[i].score > pairs[j].score
		}
		return pairs[i].id < pairs[j].id
	})
	if topK > 0 && len(pairs) > topK {
		pairs = pairs[:topK]
	}
	results := make([]SearchResult, len(pairs))
	for i, p := range pairs {
		results[i] = SearchResult{ID: p.id, Score: p.score}
	}
	return results
}

// Train initializes centroids using k-means++ style initialization.
func (ivf *IVFIndex) Train() error {
	if len(ivf.vectors) < ivf.nclusters {
		return fmt.Errorf("ivf: need at least %d vectors for %d clusters", ivf.nclusters, ivf.nclusters)
	}

	// Collect all vectors.
	allIDs := make([]string, 0, len(ivf.vectors))
	for id := range ivf.vectors {
		allIDs = append(allIDs, id)
	}
	// Sort so centroid initialization and cluster assignment are deterministic
	// regardless of map iteration order.
	sort.Strings(allIDs)

	// Initialize centroids with k-means++.
	ivf.centroids = make([][]float32, ivf.nclusters)
	ivf.centroids[0] = ivf.vectors[allIDs[ivf.rng.Intn(len(allIDs))]]

	for c := 1; c < ivf.nclusters; c++ {
		// Compute distances to nearest centroid.
		distances := make([]float64, len(allIDs))
		for i, id := range allIDs {
			minDist := math.MaxFloat64
			for j := 0; j < c; j++ {
				d := ivf.distance(ivf.vectors[id], ivf.centroids[j])
				if d < minDist {
					minDist = d
				}
			}
			distances[i] = minDist
		}

		// Choose next centroid with probability proportional to distance squared.
		total := 0.0
		for _, d := range distances {
			total += d
		}
		r := ivf.rng.Float64() * total
		acc := 0.0
		for i, d := range distances {
			acc += d
			if acc >= r {
				ivf.centroids[c] = make([]float32, len(ivf.vectors[allIDs[i]]))
				copy(ivf.centroids[c], ivf.vectors[allIDs[i]])
				break
			}
		}
	}

	// Reassign vectors to clusters in sorted ID order for deterministic output.
	ivf.clusters = make(map[int][]string)
	for _, id := range allIDs {
		cID := ivf.assignCluster(ivf.vectors[id])
		ivf.clusters[cID] = append(ivf.clusters[cID], id)
	}

	return nil
}

func (ivf *IVFIndex) assignCluster(vector []float32) int {
	if len(ivf.centroids) == 0 {
		return 0
	}
	bestCluster := 0
	bestDist := math.MaxFloat64
	for i, centroid := range ivf.centroids {
		d := ivf.distance(vector, centroid)
		if d < bestDist {
			bestDist = d
			bestCluster = i
		}
	}
	return bestCluster
}

func (ivf *IVFIndex) nearestCentroids(query []float32, n int) []int {
	if len(ivf.centroids) == 0 {
		return nil
	}

	type scored struct {
		id    int
		score float64
	}
	scores := make([]scored, len(ivf.centroids))
	for i, c := range ivf.centroids {
		scores[i] = scored{i, ivf.distance(query, c)}
	}
	sort.Slice(scores, func(i, j int) bool {
		return scores[i].score < scores[j].score
	})
	if n > len(scores) {
		n = len(scores)
	}

	result := make([]int, n)
	for i := 0; i < n; i++ {
		result[i] = scores[i].id
	}
	return result
}

func (ivf *IVFIndex) distance(a, b []float32) float64 {
	if len(a) != len(b) {
		return math.MaxFloat64
	}
	var sum float64
	for i := range a {
		d := float64(a[i] - b[i])
		sum += d * d
	}
	return math.Sqrt(sum)
}

// Len returns the number of vectors.
func (ivf *IVFIndex) Len() int {
	return len(ivf.vectors)
}

// SerializableIVF is the gob-serializable form of IVFIndex. All fields must be
// exported for gob to encode them.
type SerializableIVF struct {
	NClusters int
	NProbe    int
	Centroids [][]float32
	Clusters  map[int][]string
	Vectors   map[string][]float32
}

// Save serializes the IVF index.
func (ivf *IVFIndex) Save(w io.Writer) error {
	s := SerializableIVF{
		NClusters: ivf.nclusters,
		NProbe:    ivf.nprobe,
		Centroids: ivf.centroids,
		Clusters:  ivf.clusters,
		Vectors:   ivf.vectors,
	}
	enc := gob.NewEncoder(w)
	return enc.Encode(s)
}

// Load deserializes the IVF index.
func (ivf *IVFIndex) Load(r io.Reader) error {
	var s SerializableIVF
	dec := gob.NewDecoder(r)
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("ivf load: %w", err)
	}
	ivf.nclusters = s.NClusters
	ivf.nprobe = s.NProbe
	ivf.centroids = s.Centroids
	ivf.clusters = s.Clusters
	ivf.vectors = s.Vectors
	if ivf.clusters == nil {
		ivf.clusters = make(map[int][]string)
	}
	if ivf.vectors == nil {
		ivf.vectors = make(map[string][]float32)
	}
	if ivf.rng == nil {
		ivf.rng = rand.New(rand.NewSource(42))
	}
	return nil
}

// RemoveVector removes a vector from the index.
func (ivf *IVFIndex) RemoveVector(id string) {
	delete(ivf.vectors, id)
	for cID, ids := range ivf.clusters {
		for i, vid := range ids {
			if vid == id {
				ivf.clusters[cID] = append(ids[:i], ids[i+1:]...)
				break
			}
		}
	}
}

// Marshal serializes the index to a byte slice.
func (ivf *IVFIndex) Marshal() ([]byte, error) {
	var buf bytes.Buffer
	if err := ivf.Save(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Unmarshal restores the index from a byte slice.
func (ivf *IVFIndex) Unmarshal(data []byte) error {
	buf := bytes.NewReader(data)
	return ivf.Load(buf)
}
