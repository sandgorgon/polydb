package engine

import (
	"context"

	"github.com/sandgorgon/polydb/internal/storage/lsm"
)

// Compacting a database (compact database, spec/rhizome.md §10): deleted
// data leaves the storage files only as background work rewrites them,
// which for data that is rarely written can take long. After a purge,
// compacting removes it from disk now: the large values nothing
// references, by rewriting every blob segment that holds any garbage, and
// the deleted keys, by compacting every level of the key-value store.
// Versions that a transaction open meanwhile can still read stay until a
// later compaction.

// CompactResult reports a compaction.
type CompactResult struct {
	Blobs       int   // large values removed
	Segments    int   // blob segment files removed
	BytesBefore int64 // storage size before
	BytesAfter  int64 // and after
}

// compactor is the store's part: lsm.Store compacts; a memory store has
// nothing on disk.
type compactor interface {
	CompactAll() error
	Metrics() lsm.Metrics
}

// Compact compacts the database's storage. It may take long on a large
// database; it stops between steps when ctx ends.
func (db *DB) Compact(ctx context.Context) (CompactResult, error) {
	var r CompactResult
	r.BytesBefore = db.storageBytes()
	if err := db.blobs.Seal(); err != nil {
		return r, wrap(CodeInternal, err)
	}
	br, err := db.collectBlobs(ctx, true)
	r.Blobs, r.Segments = br.Blobs, br.Segments
	if err != nil {
		return r, err
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if c, ok := db.mgr.Store().(compactor); ok {
		if err := c.CompactAll(); err != nil {
			return r, wrap(CodeInternal, err)
		}
	}
	r.BytesAfter = db.storageBytes()
	return r, nil
}

// storageBytes is the database's size on disk: its tables, its
// write-ahead log (writes not yet flushed to tables, which compacting
// flushes) and its blob segments (0 for a memory database's tables).
func (db *DB) storageBytes() int64 {
	var n int64
	if c, ok := db.mgr.Store().(compactor); ok {
		m := c.Metrics()
		for _, l := range m.Levels {
			n += int64(l.Bytes)
		}
		n += m.LogBytes
	}
	total, _ := db.blobs.Size()
	return n + total
}
