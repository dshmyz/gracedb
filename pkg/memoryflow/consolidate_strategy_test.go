package memoryflow

import (
	"context"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// memRec builds a MemoryRecord with the strength-relevant fields set.
func memRec(id string, importance float64, created, updated time.Time, content string) *types.MemoryRecord {
	return &types.MemoryRecord{
		ID:         id,
		Content:    content,
		Importance: importance,
		CreatedAt:  created,
		UpdatedAt:  updated,
	}
}

func TestSelectByStrength(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("weak", 0.1, now, now, "w"),
		memRec("strong", 0.9, now, now, "s"),
		memRec("mid", 0.5, now, now, "m"),
	}
	got := SelectByStrength(cluster, now)
	if got.ID != "strong" {
		t.Errorf("SelectByStrength = %s, want strong", got.ID)
	}
	// Tie on importance still resolves deterministically (by id as tiebreaker).
	tie := []*types.MemoryRecord{
		memRec("z", 0.5, now, now, "z"),
		memRec("a", 0.5, now, now, "a"),
	}
	got = SelectByStrength(tie, now)
	if got.ID != "a" {
		t.Errorf("strength tiebreak = %s, want a", got.ID)
	}
}

func TestSelectByImportance(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("low", 0.1, now, now, "l"),
		memRec("high", 0.8, now, now, "h"),
	}
	if got := SelectByImportance(cluster, now); got.ID != "high" {
		t.Errorf("SelectByImportance = %s, want high", got.ID)
	}
}

func TestSelectByRecency(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("old", 0, now, now.Add(-2*time.Hour), "o"),
		memRec("recent", 0, now, now.Add(-time.Minute), "r"),
	}
	if got := SelectByRecency(cluster, now); got.ID != "recent" {
		t.Errorf("SelectByRecency = %s, want recent", got.ID)
	}
}

func TestSelectByOldestNewest(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("yellow", 0, now.Add(-3*time.Hour), now, "y"),
		memRec("green", 0, now.Add(-1*time.Hour), now, "g"),
	}
	if got := SelectByOldest(cluster, now); got.ID != "yellow" {
		t.Errorf("SelectByOldest = %s, want yellow", got.ID)
	}
	if got := SelectByNewest(cluster, now); got.ID != "green" {
		t.Errorf("SelectByNewest = %s, want green", got.ID)
	}
}

func TestResolveMainPicker_UnknownFallsBackToStrength(t *testing.T) {
	now := time.Now()
	picker := resolveMainPicker(ConsolidateOptions{MainBy: "bogus"})
	cluster := []*types.MemoryRecord{
		memRec("a", 0.2, now, now, "a"),
		memRec("b", 0.9, now, now, "b"),
	}
	if got := picker(cluster, now); got.ID != "b" {
		t.Errorf("unknown MainBy should fall back to strength, got %s", got.ID)
	}
}

func TestResolveMainPicker_CustomUsesSelector(t *testing.T) {
	now := time.Now()
	// Custom: pick the shortest-content member.
	want := "short"
	picker := resolveMainPicker(ConsolidateOptions{
		MainBy: "custom",
		MainSelector: func(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
			var best *types.MemoryRecord
			for _, m := range cluster {
				if best == nil || len(m.Content) < len(best.Content) {
					best = m
				}
			}
			return best
		},
	})
	_ = want
	cluster := []*types.MemoryRecord{
		memRec("longword", 0, now, now, "abcdefgh"),
		memRec("short", 0, now, now, "ab"),
	}
	if got := picker(cluster, now); got.ID != "short" {
		t.Errorf("custom selector should pick shortest, got %s", got.ID)
	}
}

func TestResolveMainPicker_CustomNilSelectorFallsBack(t *testing.T) {
	now := time.Now()
	picker := resolveMainPicker(ConsolidateOptions{MainBy: "custom", MainSelector: nil})
	cluster := []*types.MemoryRecord{
		memRec("a", 0.2, now, now, "a"),
		memRec("b", 0.9, now, now, "b"),
	}
	if got := picker(cluster, now); got.ID != "b" {
		t.Errorf("custom with nil selector should fall back to strength, got %s", got.ID)
	}
}

// Integration: MainBy selects the surviving main memory in a real consolidation.
func TestConsolidateMemories_MainByImportance(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "low", UserID: "u", Namespace: "ns", Content: "low content", Vector: vec1a, Importance: 0.1})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "high", UserID: "u", Namespace: "ns", Content: "high content", Vector: vec1b, Importance: 0.9})

	_, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    true,
		MainBy:              "importance",
	})
	if err != nil {
		t.Fatal(err)
	}
	// high has greater importance and must be the survivor.
	if _, ok := db.records["high"]; !ok {
		t.Errorf("MainBy=importance should keep 'high', records=%v", recordIDs(db))
	}
	if _, ok := db.records["low"]; ok {
		t.Errorf("MainBy=importance should drop 'low', records=%v", recordIDs(db))
	}
}

func recordIDs(db *fakeDB) []string {
	ids := make([]string, 0, len(db.records))
	for id := range db.records {
		ids = append(ids, id)
	}
	return ids
}

func TestMergeContents_CustomSeparator(t *testing.T) {
	main := memRec("m", 0, time.Now(), time.Now(), "alpha")
	subs := []*types.MemoryRecord{memRec("s1", 0, time.Now(), time.Now(), "beta")}
	got := mergeContentsWith(main, subs, ConsolidateOptions{MergeSeparator: "; ", Deduplicate: boolPtr(true)})
	if got != "alpha; beta" {
		t.Errorf("mergeContentsWith separator = %q, want \"alpha; beta\"", got)
	}
}

func TestMergeContents_DeduplicateFalseKeepsDupes(t *testing.T) {
	main := memRec("m", 0, time.Now(), time.Now(), "same")
	subs := []*types.MemoryRecord{memRec("s1", 0, time.Now(), time.Now(), "same")}
	got := mergeContentsWith(main, subs, ConsolidateOptions{MergeSeparator: " | ", Deduplicate: boolPtr(false)})
	if got != "same | same" {
		t.Errorf("Deduplicate=false should keep dupe, got %q", got)
	}
	// With dedup on, the duplicate collapses.
	got = mergeContentsWith(main, subs, ConsolidateOptions{MergeSeparator: " | ", Deduplicate: boolPtr(true)})
	if got != "same" {
		t.Errorf("Deduplicate=true should collapse dupe, got %q", got)
	}
}

func TestMergeContents_CustomContentMerger(t *testing.T) {
	main := memRec("m", 0, time.Now(), time.Now(), "A")
	subs := []*types.MemoryRecord{memRec("s1", 0, time.Now(), time.Now(), "B")}
	opts := ConsolidateOptions{
		ContentMerger: func(main string, subContents []string) string {
			return main + "->[" + subContents[0] + "]"
		},
	}
	got := mergeContentsWith(main, subs, opts)
	if got != "A->[B]" {
		t.Errorf("ContentMerger result = %q, want \"A->[B]\"", got)
	}
}

func TestMergeMetadata_CustomMetadataMerger(t *testing.T) {
	main := memRec("m", 0, time.Now(), time.Now(), "A")
	main.Metadata = map[string]any{"k": "main", "only": "m"}
	sub := memRec("s", 0, time.Now(), time.Now(), "B")
	sub.Metadata = map[string]any{"k": "sub", "only": "s"}
	opts := ConsolidateOptions{
		// Sub wins on conflict.
		MetadataMerger: func(main, subs []*types.MemoryRecord) map[string]any {
			out := make(map[string]any)
			for _, m := range append([]*types.MemoryRecord{main[0]}, subs...) {
				for k, v := range m.Metadata {
					out[k] = v
				}
			}
			return out
		},
	}
	got := mergeMetadataWith(main, []*types.MemoryRecord{sub}, opts)
	if got["k"] != "sub" {
		t.Errorf("MetadataMerger should let sub win, got %v", got["k"])
	}
	if got["only"] != "s" {
		t.Errorf("MetadataMerger should merge sub-only key, got %v", got["only"])
	}
}

func boolPtr(b bool) *bool { return &b }

func TestGreedySeedClusterer_GroupsBySimilarity(t *testing.T) {
	var recs []*types.MemoryRecord
	recs = append(recs, memRec("a1", 0, time.Time{}, time.Time{}, "c"), memRec("a2", 0, time.Time{}, time.Time{}, "c")) // similar (vec1)
	// Attach vectors manually since memRec doesn't set them.
	recs[0].Vector = vec1a
	recs[1].Vector = vec1b
	// Orthogonal third member.
	recs = append(recs, memRec("b1", 0, time.Time{}, time.Time{}, "c"))
	recs[2].Vector = vec2a

	// Force id order a1,a2,b1 and cluster by seed similarity.
	sortIDs(recs)
	clusters := GreedySeedClusterer(recs, 0.9, 0)
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters from greedy seed, got %d", len(clusters))
	}
	if len(clusters[0]) != 2 {
		t.Errorf("first cluster should hold the two vec1 members, got %d members", len(clusters[0]))
	}
}

func TestGreedySeedClusterer_MaxClusterSize(t *testing.T) {
	// Four near-identical vec1 members would all join one cluster; max=2 must
	// trim it to two.
	var recs []*types.MemoryRecord
	for i := 0; i < 4; i++ {
		r := memRec(string(rune('a'+i)), 0, time.Time{}, time.Time{}, "c")
		r.Vector = vec1a
		recs = append(recs, r)
	}
	sortIDs(recs)
	clusters := GreedySeedClusterer(recs, 0.9, 2)
	if len(clusters) != 2 {
		t.Fatalf("max=2 with 4 members should yield 2 clusters, got %d", len(clusters))
	}
	if len(clusters[0]) != 2 || len(clusters[1]) != 2 {
		t.Errorf("each cluster should hold exactly 2 members, got %d and %d", len(clusters[0]), len(clusters[1]))
	}
}

func TestResolveClusterer_CustomOverrides(t *testing.T) {
	// Custom clusterer: every record its own cluster.
	custom := func(recs []*types.MemoryRecord, _ float64) [][]*types.MemoryRecord {
		out := make([][]*types.MemoryRecord, len(recs))
		for i := range recs {
			out[i] = []*types.MemoryRecord{recs[i]}
		}
		return out
	}
	cl := resolveClusterer(ConsolidateOptions{Clusterer: custom})
	recs := []*types.MemoryRecord{memRec("x", 0, time.Time{}, time.Time{}, "c"), memRec("y", 0, time.Time{}, time.Time{}, "c")}
	got := cl(recs, 0.9)
	if len(got) != 2 {
		t.Fatalf("custom clusterer should isolate each record, got %d clusters", len(got))
	}
}

func TestResolveClusterer_MaxAppliesToCustom(t *testing.T) {
	// Custom clusterer returning one big cluster; MaxClusterSize must still trim.
	custom := func(recs []*types.MemoryRecord, _ float64) [][]*types.MemoryRecord {
		return [][]*types.MemoryRecord{recs}
	}
	cl := resolveClusterer(ConsolidateOptions{Clusterer: custom, MaxClusterSize: 2})
	recs := []*types.MemoryRecord{
		memRec("a", 0, time.Time{}, time.Time{}, "c"),
		memRec("b", 0, time.Time{}, time.Time{}, "c"),
		memRec("c", 0, time.Time{}, time.Time{}, "c"),
	}
	got := cl(recs, 0.9)
	if len(got[0]) != 2 {
		t.Fatalf("MaxClusterSize=2 should trim custom cluster to 2, got %d", len(got[0]))
	}
}

// TestConsolidateMemories_MaxClusterSize integration: a 3-member cluster only
// consolidates 2, leaving one untouched.
func TestConsolidateMemories_MaxClusterSize(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "p1", UserID: "u", Namespace: "ns", Content: "one", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "p2", UserID: "u", Namespace: "ns", Content: "two", Vector: vec1b})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "p3", UserID: "u", Namespace: "ns", Content: "three", Vector: vec1a})

	res, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    true,
		MaxClusterSize:      2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Clusters != 1 {
		t.Errorf("expected 1 cluster, got %d", res.Clusters)
	}
	// One main absorbed one sub; the third member stays untouched.
	if len(db.records) != 2 {
		t.Errorf("expected 2 survivors with MaxClusterSize=2, got %d", len(db.records))
	}
}
