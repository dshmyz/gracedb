package graph

import (
	"fmt"
	"sync"
	"time"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/google/uuid"
)

const (
	nodePrefix     = "graph:node:"
	edgePrefix     = "graph:edge:"
	edgeFromPrefix = "graph:edge:from:"
	edgeToPrefix   = "graph:edge:to:"
	edgeTypePrefix = "graph:edge:type:"
	nodeTypePrefix = "graph:node:type:"
)

// GraphStore is a property graph store backed by a KVBackend.
type GraphStore struct {
	kv store.KVBackend
	mu sync.RWMutex
}

// edgeIndexKeys returns the secondary index keys for an edge's current
// endpoints and type.
func edgeIndexKeys(edge *GraphEdge) [][]byte {
	keys := [][]byte{
		[]byte(fmt.Sprintf("%s%s:%s:%s", edgeFromPrefix, edge.FromNodeID, edge.Type, edge.ID)),
		[]byte(fmt.Sprintf("%s%s:%s:%s", edgeToPrefix, edge.ToNodeID, edge.Type, edge.ID)),
	}
	if edge.Type != "" {
		keys = append(keys, []byte(fmt.Sprintf("%s%s:%s", edgeTypePrefix, edge.Type, edge.ID)))
	}
	return keys
}

// NewGraphStore creates a new graph store over a KVBackend.
func NewGraphStore(kv store.KVBackend) *GraphStore {
	return &GraphStore{kv: kv}
}

// UpsertNode inserts or updates a node.
func (g *GraphStore) UpsertNode(node *GraphNode) error {
	if node.ID == "" {
		node.ID = uuid.New().String()
	}
	if node.CreatedAt.IsZero() {
		node.CreatedAt = time.Now()
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	return g.kv.Update(func(tx store.KVTxn) error {
		// Remove the type index of the previous version so a type change or
		// clear cannot leave an orphaned entry behind.
		if val, err := tx.Get([]byte(nodePrefix + node.ID)); err == nil {
			if old, uerr := UnmarshalNode(val); uerr == nil && old.Type != "" {
				if err := tx.Delete([]byte(fmt.Sprintf("%s%s:%s", nodeTypePrefix, old.Type, node.ID))); err != nil {
					return err
				}
			}
		} else if err != store.ErrKVNotFound {
			return err
		}

		data, err := node.Marshal()
		if err != nil {
			return err
		}
		key := []byte(nodePrefix + node.ID)
		if err := tx.Set(key, data); err != nil {
			return err
		}

		// Index by type.
		if node.Type != "" {
			typeKey := []byte(fmt.Sprintf("%s%s:%s", nodeTypePrefix, node.Type, node.ID))
			if err := tx.Set(typeKey, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetNode fetches a node by ID.
func (g *GraphStore) GetNode(id string) (*GraphNode, error) {
	var node *GraphNode
	err := g.kv.View(func(tx store.KVTxn) error {
		val, err := tx.Get([]byte(nodePrefix + id))
		if err != nil {
			return err
		}
		node, err = UnmarshalNode(val)
		return err
	})
	return node, err
}

// DeleteNode removes a node and its incident edges.
func (g *GraphStore) DeleteNode(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.kv.Update(func(tx store.KVTxn) error {
		// Delete node and its type index entry.
		if val, err := tx.Get([]byte(nodePrefix + id)); err == nil {
			if node, uerr := UnmarshalNode(val); uerr == nil && node.Type != "" {
				if err := tx.Delete([]byte(fmt.Sprintf("%s%s:%s", nodeTypePrefix, node.Type, id))); err != nil {
					return err
				}
			}
		} else if err != store.ErrKVNotFound {
			return err
		}
		if err := tx.Delete([]byte(nodePrefix + id)); err != nil {
			return err
		}

		// Collect edge IDs to delete.
		var edgeIDs []string

		// Delete outgoing edge indexes and collect edge IDs.
		fromPrefix := fmt.Sprintf("%s%s:", edgeFromPrefix, id)
		eIDs, err := scanIndexKeys(tx, fromPrefix)
		if err != nil {
			return err
		}
		edgeIDs = append(edgeIDs, eIDs...)
		if err := deleteEdgesByPrefix(tx, fromPrefix); err != nil {
			return err
		}

		// Delete incoming edge indexes and collect edge IDs.
		toPrefix := fmt.Sprintf("%s%s:", edgeToPrefix, id)
		eIDs, err = scanIndexKeys(tx, toPrefix)
		if err != nil {
			return err
		}
		edgeIDs = append(edgeIDs, eIDs...)
		if err := deleteEdgesByPrefix(tx, toPrefix); err != nil {
			return err
		}

		// Delete main edge entries and their type-index entries.
		seen := make(map[string]bool)
		for _, eID := range edgeIDs {
			if seen[eID] {
				continue
			}
			seen[eID] = true
			// Load the type before deleting the main entry so the type-index
			// key can be computed.
			var eType string
			if edge, err := g.loadEdge(tx, eID); err == nil {
				eType = edge.Type
			}
			if err := tx.Delete([]byte(edgePrefix + eID)); err != nil {
				return err
			}
			// Clean up the edge-type index so it does not leak orphaned
			// entries after node deletion (DeleteEdge does this, DeleteNode
			// must too).
			if eType != "" {
				typeKey := []byte(fmt.Sprintf("%s%s:%s", edgeTypePrefix, eType, eID))
				if err := tx.Delete(typeKey); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// UpsertEdge inserts or updates an edge.
func (g *GraphStore) UpsertEdge(edge *GraphEdge) error {
	if edge.ID == "" {
		edge.ID = uuid.New().String()
	}
	if edge.CreatedAt.IsZero() {
		edge.CreatedAt = time.Now()
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	return g.kv.Update(func(tx store.KVTxn) error {
		// Remove the previous version's index keys before writing the current
		// ones; otherwise endpoint/type changes leave stale entries.
		if val, err := tx.Get([]byte(edgePrefix + edge.ID)); err == nil {
			old, uerr := UnmarshalEdge(val)
			if uerr != nil {
				return uerr
			}
			for _, k := range edgeIndexKeys(old) {
				if err := tx.Delete(k); err != nil {
					return err
				}
			}
		} else if err != store.ErrKVNotFound {
			return err
		}

		data, err := edge.Marshal()
		if err != nil {
			return err
		}

		// Main edge entry.
		if err := tx.Set([]byte(edgePrefix+edge.ID), data); err != nil {
			return err
		}
		// From -> To index.
		fromKey := []byte(fmt.Sprintf("%s%s:%s:%s", edgeFromPrefix, edge.FromNodeID, edge.Type, edge.ID))
		if err := tx.Set(fromKey, []byte(edge.ID)); err != nil {
			return err
		}
		// To -> From index.
		toKey := []byte(fmt.Sprintf("%s%s:%s:%s", edgeToPrefix, edge.ToNodeID, edge.Type, edge.ID))
		if err := tx.Set(toKey, []byte(edge.ID)); err != nil {
			return err
		}
		// Type index.
		if edge.Type != "" {
			typeKey := []byte(fmt.Sprintf("%s%s:%s", edgeTypePrefix, edge.Type, edge.ID))
			if err := tx.Set(typeKey, []byte(edge.ID)); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetEdge fetches an edge by ID.
func (g *GraphStore) GetEdge(id string) (*GraphEdge, error) {
	var edge *GraphEdge
	err := g.kv.View(func(tx store.KVTxn) error {
		val, err := tx.Get([]byte(edgePrefix + id))
		if err != nil {
			return err
		}
		edge, err = UnmarshalEdge(val)
		return err
	})
	return edge, err
}

// DeleteEdge removes an edge by ID.
func (g *GraphStore) DeleteEdge(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.kv.Update(func(tx store.KVTxn) error {
		edge, err := g.loadEdge(tx, id)
		if err != nil {
			if err == store.ErrKVNotFound {
				return nil
			}
			return err
		}

		// Delete main entry and indexes.
		keys := append([][]byte{[]byte(edgePrefix + id)}, edgeIndexKeys(edge)...)
		for _, k := range keys {
			if err := tx.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetNeighbors returns neighbors of a node.
func (g *GraphStore) GetNeighbors(nodeID string, opts NeighborOptions) ([]*GraphNode, []*GraphEdge, error) {
	if opts.Direction == "" {
		opts.Direction = "out"
	}

	// Each collected edge records whether it was found via an outgoing (from)
	// or incoming (to) index. This determines which endpoint is the neighbor,
	// and is required to resolve the correct neighbor for Direction "both".
	type edgeHit struct {
		id       string
		outgoing bool // true: edge.FromNodeID == nodeID; false: edge.ToNodeID == nodeID
	}
	var hits []edgeHit
	err := g.kv.View(func(tx store.KVTxn) error {
		if opts.Direction == "out" || opts.Direction == "both" {
			prefix := fmt.Sprintf("%s%s:", edgeFromPrefix, nodeID)
			eIDs, err := g.scanEdgePrefix(tx, prefix, opts)
			if err != nil {
				return err
			}
			for _, id := range eIDs {
				hits = append(hits, edgeHit{id: id, outgoing: true})
			}
		}
		if opts.Direction == "in" || opts.Direction == "both" {
			prefix := fmt.Sprintf("%s%s:", edgeToPrefix, nodeID)
			eIDs, err := g.scanEdgePrefix(tx, prefix, opts)
			if err != nil {
				return err
			}
			for _, id := range eIDs {
				hits = append(hits, edgeHit{id: id, outgoing: false})
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	if opts.Limit > 0 && len(hits) > opts.Limit {
		hits = hits[:opts.Limit]
	}

	var nodes []*GraphNode
	var edges []*GraphEdge
	seen := make(map[string]*GraphNode)

	for _, h := range hits {
		edge, err := g.GetEdge(h.id)
		if err != nil {
			continue
		}
		// Ignore stale secondary-index hits (e.g. left by older versions) whose
		// edge no longer actually touches the queried node.
		if h.outgoing && edge.FromNodeID != nodeID {
			continue
		}
		if !h.outgoing && edge.ToNodeID != nodeID {
			continue
		}
		edges = append(edges, edge)

		// Determine which endpoint is the neighbor. For outgoing edges the
		// neighbor is the target; for incoming edges it is the source.
		neighborID := edge.ToNodeID
		if !h.outgoing {
			neighborID = edge.FromNodeID
		}

		if _, ok := seen[neighborID]; !ok {
			node, err := g.GetNode(neighborID)
			if err != nil {
				continue
			}
			// Filter by node type.
			if len(opts.NodeTypes) > 0 && !containsStr(opts.NodeTypes, node.Type) {
				continue
			}
			seen[neighborID] = node
			nodes = append(nodes, node)
		}
	}

	return nodes, edges, nil
}

func (g *GraphStore) scanEdgePrefix(tx store.KVTxn, prefix string, opts NeighborOptions) ([]string, error) {
	it := tx.NewIterator([]byte(prefix))
	defer it.Close()

	var edgeIDs []string
	for ; it.Valid(); it.Next() {
		eID := string(it.Value())

		// Load edge to filter by type.
		if len(opts.EdgeTypes) > 0 {
			edge, err := g.loadEdge(tx, eID)
			if err != nil {
				continue
			}
			if !containsStr(opts.EdgeTypes, edge.Type) {
				continue
			}
		}
		edgeIDs = append(edgeIDs, eID)
	}
	return edgeIDs, nil
}

func (g *GraphStore) loadEdge(tx store.KVTxn, id string) (*GraphEdge, error) {
	val, err := tx.Get([]byte(edgePrefix + id))
	if err != nil {
		return nil, err
	}
	return UnmarshalEdge(val)
}

func scanIndexKeys(tx store.KVTxn, prefix string) ([]string, error) {
	it := tx.NewIterator([]byte(prefix))
	defer it.Close()

	var ids []string
	for ; it.Valid(); it.Next() {
		val := string(it.Value())
		if val != "" {
			ids = append(ids, val)
		}
	}
	return ids, nil
}

func deleteEdgesByPrefix(tx store.KVTxn, prefix string) error {
	it := tx.NewIterator([]byte(prefix))
	defer it.Close()

	// Collect keys then delete after the loop: backends (include badger) do not
	// allow deleting while iterating the same iterator.
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		keys = append(keys, it.Key())
	}
	for _, key := range keys {
		if err := tx.Delete(key); err != nil {
			return err
		}
	}
	return nil
}

func containsStr(slice []string, s string) bool {
	for _, x := range slice {
		if x == s {
			return true
		}
	}
	return false
}
