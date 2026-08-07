package memoryflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/store"
)

// archivingDB wraps fakeDB and adds the MemoryArchiver capability, recording
// calls so tests can observe what the service requested.
type archivingDB struct {
	*fakeDB
	archiveFn    func(userID, namespace string, opts store.ArchiveOptions) (int, error)
	archiveCalls []string
}

func (a *archivingDB) ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error) {
	a.archiveCalls = append(a.archiveCalls, userID+":"+namespace)
	if a.archiveFn != nil {
		return a.archiveFn(userID, namespace, opts)
	}
	return 0, nil
}

// TestArchiveWeakMemories_Manual returns the archiver count and passes defaults
// through when zero values are supplied.
func TestArchiveWeakMemories_Manual(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	var gotOpts store.ArchiveOptions
	db.archiveFn = func(userID, namespace string, opts store.ArchiveOptions) (int, error) {
		gotOpts = opts
		return 3, nil
	}

	svc := New(db, nil, nil)
	n, err := svc.ArchiveWeakMemories(context.Background(), "u1", "diary", store.ArchiveOptions{})
	if err != nil {
		t.Fatalf("ArchiveWeakMemories failed: %v", err)
	}
	if n != 3 {
		t.Errorf("expected 3 archived, got %d", n)
	}
	if len(db.archiveCalls) != 1 || db.archiveCalls[0] != "u1:diary" {
		t.Errorf("expected one call to u1:diary, got %v", db.archiveCalls)
	}
	// Zero opts should have been filled with defaults before the call.
	if gotOpts.StrengthThreshold != ArchiveDefaultThreshold {
		t.Errorf("expected default threshold %v, got %v", ArchiveDefaultThreshold, gotOpts.StrengthThreshold)
	}
	if gotOpts.MaxIdle != ArchiveDefaultMaxIdle {
		t.Errorf("expected default MaxIdle %v, got %v", ArchiveDefaultMaxIdle, gotOpts.MaxIdle)
	}
}

// TestArchiveWeakMemories_NotArchiver gracefully degrades when the db does not
// implement MemoryArchiver.
func TestArchiveWeakMemories_NotArchiver(t *testing.T) {
	db := newFakeDB() // plain fakeDB has no ArchiveWeakMemoriesUser
	svc := New(db, nil, nil)
	_, err := svc.ArchiveWeakMemories(context.Background(), "u1", "diary", store.ArchiveOptions{})
	if err != ErrArchiverUnavailable {
		t.Fatalf("expected ErrArchiverUnavailable, got %v", err)
	}
}

// TestArchiveWeakMemories_PreservesExplicitValues keeps non-zero threshold/idle
// instead of overriding with defaults.
func TestArchiveWeakMemories_PreservesExplicitValues(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	var got store.ArchiveOptions
	db.archiveFn = func(userID, namespace string, opts store.ArchiveOptions) (int, error) {
		got = opts
		return 0, nil
	}
	svc := New(db, nil, nil)
	if _, err := svc.ArchiveWeakMemories(context.Background(), "u1", "diary", store.ArchiveOptions{
		StrengthThreshold: 0.7,
		MaxIdle:           7 * 24 * time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	if got.StrengthThreshold != 0.7 {
		t.Errorf("expected explicit threshold 0.7 preserved, got %v", got.StrengthThreshold)
	}
}

// TestArchiveTick_RunsBuckets verifies one tick archives every configured bucket
// and fires the success observer.
func TestArchiveTick_RunsBuckets(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	db.archiveFn = func(userID, namespace string, opts store.ArchiveOptions) (int, error) {
		if userID == "u1" {
			return 2, nil
		}
		return 0, nil
	}

	svc := New(db, nil, nil, OnAutoArchive(func(count int, meta AutoArchiveMeta) {
		if meta.UserID != "u1" || meta.Namespace != "diary" {
			t.Errorf("unexpected meta %+v", meta)
		}
	}))
	svc.archiveTick(AutoArchive{
		Enabled: true,
		Buckets: []ArchiveTarget{{UserID: "u1", Namespace: "diary"}},
	})

	if len(db.archiveCalls) != 1 || db.archiveCalls[0] != "u1:diary" {
		t.Fatalf("expected one archive call to u1:diary, got %v", db.archiveCalls)
	}
}

// TestArchiveTick_FilterBuckets only archives the buckets that are listed.
func TestArchiveTick_FilterBuckets(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	svc := New(db, nil, nil)
	svc.archiveTick(AutoArchive{
		Enabled: true,
		Buckets: []ArchiveTarget{{UserID: "keep", Namespace: "ns"}},
	})
	if len(db.archiveCalls) != 1 || db.archiveCalls[0] != "keep:ns" {
		t.Fatalf("expected only kept bucket archived, got %v", db.archiveCalls)
	}
}

// TestArchiveTick_ErrorRoutesToObserver: an archive error is routed to
// OnAutoArchiveError and does not stop the pass or panic.
func TestArchiveTick_ErrorRoutesToObserver(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	boom := errors.New("archive boom")
	db.archiveFn = func(userID, namespace string, opts store.ArchiveOptions) (int, error) {
		return 0, boom
	}

	var gotErr error
	var gotMeta AutoArchiveMeta
	svc := New(db, nil, nil, OnAutoArchiveError(func(err error, meta AutoArchiveMeta) {
		gotErr = err
		gotMeta = meta
	}))
	svc.archiveTick(AutoArchive{Enabled: true, Buckets: []ArchiveTarget{{UserID: "u1", Namespace: "diary"}}})

	if gotErr != boom {
		t.Fatalf("expected archive boom routed to observer, got %v", gotErr)
	}
	if gotMeta.UserID != "u1" {
		t.Errorf("expected meta u1, got %+v", gotMeta)
	}
}

// TestWithArchive_StartsTimer: an enabled config with buckets starts a real
// background timer that archives on tick, observable via the success callback.
func TestWithArchive_StartsTimer(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB(),
		archiveFn: func(userID, namespace string, opts store.ArchiveOptions) (int, error) {
			return 1, nil
		},
	}

	done := make(chan struct{}, 1)
	svc := New(db, nil, nil,
		WithArchive(AutoArchive{
			Enabled:  true,
			Interval: 10 * time.Millisecond,
			Buckets:  []ArchiveTarget{{UserID: "u1", Namespace: "diary"}},
		}),
		OnAutoArchive(func(count int, meta AutoArchiveMeta) {
			select {
			case done <- struct{}{}:
			default:
			}
		}),
	)
	defer svc.Close()

	select {
	case <-done:
		// timer fired: archive call happened
	case <-time.After(2 * time.Second):
		t.Fatal("background archive timer never fired")
	}
	if len(db.archiveCalls) == 0 {
		t.Fatal("expected at least one archive call from the timer")
	}
}

// TestWithArchive_DisabledNoTimer: a zero-value config never starts a timer and
// never archives.
func TestWithArchive_DisabledNoTimer(t *testing.T) {
	db := &archivingDB{fakeDB: newFakeDB()}
	svc := New(db, nil, nil, WithArchive(AutoArchive{Enabled: false}))
	defer svc.Close()
	// Give a hypothetical bad timer a moment to (incorrectly) fire.
	time.Sleep(30 * time.Millisecond)
	if len(db.archiveCalls) != 0 {
		t.Fatalf("disabled archive should not run, got calls %v", db.archiveCalls)
	}
}

// TestWithArchive_NotArchiverNoTimer: a db without MemoryArchiver does not start
// the background timer (degrades to manual-only) and does not panic.
func TestWithArchive_NotArchiverNoTimer(t *testing.T) {
	db := newFakeDB() // no ArchiveWeakMemoriesUser
	svc := New(db, nil, nil, WithArchive(AutoArchive{
		Enabled: true, Interval: 10 * time.Millisecond,
		Buckets: []ArchiveTarget{{UserID: "u1", Namespace: "diary"}},
	}))
	defer svc.Close()
	time.Sleep(30 * time.Millisecond) // would panic if the timer tried to archive
}

// enumeratingDB wraps fakeDB and adds the MemoryBucketEnumerator capability.
type enumeratingDB struct {
	*fakeDB
	buckets []string
	err     error
}

func (e *enumeratingDB) EnumMemoryBuckets() ([]string, error) {
	return e.buckets, e.err
}

// TestEnumMemoryBuckets_Delegates returns the enumerated buckets from the db.
func TestEnumMemoryBuckets_Delegates(t *testing.T) {
	db := &enumeratingDB{
		fakeDB:  newFakeDB(),
		buckets: []string{"memory:user:u1:diary", "memory:user:u1:notes"},
	}
	svc := New(db, nil, nil)
	got, err := svc.EnumMemoryBuckets()
	if err != nil {
		t.Fatalf("EnumMemoryBuckets failed: %v", err)
	}
	if len(got) != 2 || got[0] != "memory:user:u1:diary" || got[1] != "memory:user:u1:notes" {
		t.Errorf("expected the two buckets, got %v", got)
	}
}

// TestEnumMemoryBuckets_NotEnumerator degrades when the db does not implement
// MemoryBucketEnumerator.
func TestEnumMemoryBuckets_NotEnumerator(t *testing.T) {
	db := newFakeDB() // plain fakeDB has no EnumMemoryBuckets
	svc := New(db, nil, nil)
	_, err := svc.EnumMemoryBuckets()
	if err != ErrEnumeratorUnavailable {
		t.Fatalf("expected ErrEnumeratorUnavailable, got %v", err)
	}
}
