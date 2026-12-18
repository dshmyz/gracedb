package gracedb

import (
	"bytes"
	"fmt"
	"os"
)

// Backup creates a full database backup to the given path in the shared,
// protocol-agnostic KVBackend snapshot format. Restoring a backup is
// independent of the storage engine, so a snapshot can be moved between a
// badger-backed database and an in-memory one.
func (db *DB) Backup(path string) error {
	// Flush the underlying storage before snapshotting.
	if err := db.store_.Sync(); err != nil {
		return fmt.Errorf("flush before backup: %w", err)
	}

	// Create the backup file.
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create backup file: %w", err)
	}
	defer f.Close()

	if err := db.store_.Backup(f); err != nil {
		return fmt.Errorf("kv backup: %w", err)
	}
	return nil
}

// Restore restores the database from a backup at the given path.
// The backup data is loaded into the existing database.
func (db *DB) Restore(backupPath string) error {
	// Read the backup file.
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return fmt.Errorf("read backup file: %w", err)
	}

	r := bytes.NewReader(data)
	if err := db.store_.Restore(r); err != nil {
		return fmt.Errorf("kv restore: %w", err)
	}
	if db.rdf_ != nil {
		if err := db.rdf_.ReloadNamespaces(); err != nil {
			return fmt.Errorf("reload rdf namespaces: %w", err)
		}
	}

	// Rebuild all collection indexes after restore.
	colls, err := db.store_.ListCollections()
	if err != nil {
		return fmt.Errorf("list collections after restore: %w", err)
	}
	for _, coll := range colls {
		if err := db.store_.LoadIndex(coll.Name); err != nil {
			return fmt.Errorf("load index %s after restore: %w", coll.Name, err)
		}
	}
	return nil
}
