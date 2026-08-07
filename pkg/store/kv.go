package store

import (
	"github.com/dshmyz/gracedb/pkg/types"
)

// The KV contract is defined in pkg/types (so caller packages and types.Config
// can reference it without importing store). These aliases keep store-local and
// caller code (`store.KVBackend`, `store.KVTxn`, `store.KVIterator`) compiling
// unchanged while making the types part of the public API surface.
var ErrKVNotFound = types.ErrKVNotFound

type KVBackend = types.KVBackend
type KVTxn = types.KVTxn
type KVIterator = types.KVIterator
