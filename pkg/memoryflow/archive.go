package memoryflow

import (
	"context"
	"errors"
	"time"

	"github.com/dshmyz/gracedb/pkg/store"
)

// Defaults for archiving. Zero-valued fields in AutoArchive fall back to these.
const (
	// ArchiveDefaultInterval is the background archive tick interval.
	ArchiveDefaultInterval = 30 * time.Minute
	// ArchiveDefaultThreshold: memories with Strength strictly below this are weak.
	ArchiveDefaultThreshold = 0.4
	// ArchiveDefaultMaxIdle: memories idle longer than this qualify.
	ArchiveDefaultMaxIdle = 30 * 24 * time.Hour
)

// ErrArchiverUnavailable is returned by manual ArchiveWeakMemories when the db
// does not implement MemoryArchiver (so the store-level archive primitive is
// unreachable from this Service).
var ErrArchiverUnavailable = errors.New("memoryflow: weak-memory archiving unavailable on this DB")

// ErrEnumeratorUnavailable is returned by EnumMemoryBuckets when the db does not
// implement MemoryBucketEnumerator (so bucket enumeration is unreachable).
var ErrEnumeratorUnavailable = errors.New("memoryflow: memory bucket enumeration unavailable on this DB")

// ArchiveTarget names a user scope:namespace bucket the auto-archiver should
// maintain on its background timer.
type ArchiveTarget struct {
	UserID    string
	Namespace string
}

// AutoArchive configures the background auto-archiver. The zero value
// (Enabled=false) disables the timer; manual ArchiveWeakMemories still works.
type AutoArchive struct {
	// Enabled starts the background timer. Requires at least one Bucket.
	Enabled bool
	// Interval is the tick interval; <=0 falls back to ArchiveDefaultInterval.
	Interval time.Duration
	// Buckets lists the scope:namespace buckets to auto-maintain. Empty means
	// no auto-archiving (there is no "all buckets" enumeration).
	Buckets []ArchiveTarget
	// StrengthThreshold: memories with Strength strictly below this are weak.
	// Zero falls back to ArchiveDefaultThreshold.
	StrengthThreshold float64
	// MaxIdle: memories idle longer than this qualify. Zero falls back to
	// ArchiveDefaultMaxIdle.
	MaxIdle time.Duration
}

// AutoArchiveMeta carries the bucket context of an auto-archive run to its
// observers.
type AutoArchiveMeta struct {
	UserID    string
	Namespace string
}

// WithArchive injects the automatic archiving config into the Service. When
// Enabled and Buckets are non-empty and the db implements MemoryArchiver, it
// starts a background timer that periodically archives weak, idle memories in
// the listed buckets. A db without MemoryArchiver degrades to manual-only (no
// timer is started).
func WithArchive(cfg AutoArchive) Option {
	return func(svc *Service) {
		svc.archive = cfg
		svc.startAutoArchive()
	}
}

// startAutoArchive launches the background archive timer when the config is
// enabled, has buckets, and the db can archive. No-op otherwise.
func (s *Service) startAutoArchive() {
	cfg := s.archive
	if !cfg.Enabled || len(cfg.Buckets) == 0 {
		return
	}
	if _, ok := s.db.(MemoryArchiver); !ok {
		return // background archiving unreachable; degrade to manual-only
	}

	interval := cfg.Interval
	if interval <= 0 {
		interval = ArchiveDefaultInterval
	}
	var cancel context.CancelFunc
	ctx, cancel := context.WithCancel(context.Background())
	s.archiveCancel = cancel

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.archiveTick(cfg)
			}
		}
	}()
}

// archiveTick runs one archive pass: for each configured bucket, resolve the
// options with defaults and archive weak, idle memories. Per-bucket failures
// are routed to the onAutoArchiveError observer and never stop the pass.
func (s *Service) archiveTick(cfg AutoArchive) {
	archiver, ok := s.db.(MemoryArchiver)
	if !ok {
		return
	}
	for _, b := range cfg.Buckets {
		opts := store.ArchiveOptions{
			StrengthThreshold: cfg.StrengthThreshold,
			MaxIdle:           cfg.MaxIdle,
		}
		if opts.StrengthThreshold == 0 {
			opts.StrengthThreshold = ArchiveDefaultThreshold
		}
		if opts.MaxIdle == 0 {
			opts.MaxIdle = ArchiveDefaultMaxIdle
		}
		meta := AutoArchiveMeta{UserID: b.UserID, Namespace: b.Namespace}
		n, err := archiver.ArchiveWeakMemoriesUser(b.UserID, b.Namespace, opts)
		if err != nil {
			if s.onAutoArchiveError != nil {
				s.onAutoArchiveError(err, meta)
			}
			continue
		}
		if s.onAutoArchive != nil {
			s.onAutoArchive(n, meta)
		}
	}
}

// ArchiveWeakMemories manually archives weak, idle memories in a user bucket
// now. StrengthThreshold / MaxIdle zero fall back to the defaults. Returns the
// number of memories whose archival state changed. Requires the db to implement
// MemoryArchiver; returns ErrArchiverUnavailable otherwise.
func (s *Service) ArchiveWeakMemories(ctx context.Context, userID, namespace string, opts store.ArchiveOptions) (int, error) {
	archiver, ok := s.db.(MemoryArchiver)
	if !ok {
		return 0, ErrArchiverUnavailable
	}
	if opts.StrengthThreshold == 0 {
		opts.StrengthThreshold = ArchiveDefaultThreshold
	}
	if opts.MaxIdle == 0 {
		opts.MaxIdle = ArchiveDefaultMaxIdle
	}
	return archiver.ArchiveWeakMemoriesUser(userID, namespace, opts)
}

// EnumMemoryBuckets returns every memory bucket that currently holds at least
// one memory (deduplicated, across scopes/users/namespaces). This is the "what
// exists" complement to the explicit ArchiveTarget list the auto-archiver
// requires; a caller can enumerate and then archive each bucket. Requires the db
// to implement MemoryBucketEnumerator; returns ErrEnumeratorUnavailable
// otherwise.
func (s *Service) EnumMemoryBuckets() ([]string, error) {
	enumerator, ok := s.db.(MemoryBucketEnumerator)
	if !ok {
		return nil, ErrEnumeratorUnavailable
	}
	return enumerator.EnumMemoryBuckets()
}

// OnAutoArchive registers a callback fired after each successful automatic
// archive run, receiving the number of memories archived and the bucket context.
func OnAutoArchive(fn func(count int, meta AutoArchiveMeta)) Option {
	return func(svc *Service) {
		svc.onAutoArchive = fn
	}
}

// OnAutoArchiveError registers a callback fired when an automatic archive run
// fails. Archive errors are otherwise swallowed and never fail the caller.
func OnAutoArchiveError(fn func(err error, meta AutoArchiveMeta)) Option {
	return func(svc *Service) {
		svc.onAutoArchiveError = fn
	}
}

// Close stops the background archive timer. Safe to call multiple times; a
// service with no archive timer is unaffected.
func (s *Service) Close() {
	s.closeOnce.Do(func() {
		if s.archiveCancel != nil {
			s.archiveCancel()
		}
	})
}
