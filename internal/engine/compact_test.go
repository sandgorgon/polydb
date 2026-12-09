package engine

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
	"github.com/sandgorgon/polydb/value"
)

// filesHolding lists the files under dir whose bytes contain marker.
func filesHolding(t *testing.T, fs vfs.FS, dir string, marker []byte) []string {
	t.Helper()
	var out []string
	var walk func(dir string)
	walk = func(dir string) {
		names, err := fs.List(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			p := vfs.Join(dir, n)
			if _, err := fs.List(p); err == nil {
				walk(p)
				continue
			}
			f, err := fs.Open(p)
			if err != nil {
				continue // a lock file, or one removed meanwhile
			}
			b, err := io.ReadAll(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(b, marker) {
				out = append(out, p)
			}
		}
	}
	walk(dir)
	return out
}

// TestCompactAfterPurge checks that after a purge, compacting leaves no
// trace of the purged values in any of the database's files: neither a
// small value in the tables and log, nor a large one in blob segments.
func TestCompactAfterPurge(t *testing.T) {
	fs := vfs.NewMem()
	var now atomic.Int64
	now.Store(clock.UnixNano())
	eng := must(Open(Options{Dir: "data", FS: fs, Now: func() time.Time { return time.Unix(0, now.Load()).UTC() },
		HistorySweep: -1, StatsRefresh: -1}))
	defer eng.Close()
	db := must(eng.CreateDatabase("test"))
	update(t, db, func(tx *Tx) error {
		_, err := tx.DefineKind(model.Kind{Name: "Person", History: model.History{On: true},
			Fields: []model.FieldDef{fd("note", "text?"), fd("photo", "bytes?")}})
		return err
	})
	small := []byte("SECRET-NOTE-7f3a9c")
	big := bytes.Repeat([]byte("SECRET-PHOTO-0b41d2-"), 2<<10) // over the blob threshold
	photo := must(value.NewBytes(big, ""))
	keep := must(value.NewBytes(bytes.Repeat([]byte("kept-photo-"), 4<<10), ""))
	other := create(t, db, "Person", Fields{"note": value.MustText("other"), "photo": keep})
	p := create(t, db, "Person", Fields{"note": value.MustText(string(small)), "photo": photo})
	now.Add(int64(time.Minute))
	update(t, db, func(tx *Tx) error {
		return tx.Set(p, Fields{"note": value.MustText("later"), "photo": value.Null})
	})
	if err := db.mgr.Store().(compactor).CompactAll(); err != nil { // as if time had passed
		t.Fatal(err)
	}
	for _, m := range [][]byte{small, big[:64]} {
		if len(filesHolding(t, fs, "data", m)) == 0 {
			t.Fatalf("%q isn't on disk before the purge, so the test proves nothing", m[:12])
		}
	}

	update(t, db, func(tx *Tx) error {
		if err := tx.Delete(p); err != nil {
			return err
		}
		_, err := tx.PurgeHistory(p)
		return err
	})
	res, err := db.Compact(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range [][]byte{small, big[:64]} {
		if files := filesHolding(t, fs, "data", m); len(files) > 0 {
			t.Errorf("%q still in %v after compacting", m[:12], files)
		}
	}
	if res.Blobs != 1 || res.BytesAfter >= res.BytesBefore {
		t.Errorf("result %+v", res)
	}
	// What nothing purged stays readable.
	sameVal(t, fieldValue(t, db, other, "photo"), keep)
	if len(filesHolding(t, fs, "data", []byte("kept-photo-kept-photo-"))) == 0 {
		t.Error("the kept photo is gone from disk")
	}
}

// storageOnDisk sums the sizes of a database's tables, log and blob
// segments, as its files on disk hold them.
func storageOnDisk(t *testing.T, fs vfs.FS, dir string) int64 {
	t.Helper()
	var n int64
	var walk func(dir string, counted bool)
	walk = func(dir string, counted bool) {
		names, err := fs.List(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			p := vfs.Join(dir, name)
			if _, err := fs.List(p); err == nil {
				walk(p, name == "wal" || name == "blobs")
				continue
			}
			if !counted && !strings.HasSuffix(name, ".sst") {
				continue
			}
			f, err := fs.Open(p)
			if err != nil {
				continue
			}
			size, err := f.Size()
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			n += size
		}
	}
	walk(dir, false)
	return n
}

// The sizes compact database reports are those of the files on disk,
// including writes still only in the log, which compacting flushes to
// tables: reporting tables alone made a fresh database seem to grow.
func TestCompactSizes(t *testing.T) {
	fs := vfs.NewMem()
	eng := must(Open(Options{Dir: "data", FS: fs, Now: func() time.Time { return clock }, HistorySweep: -1, StatsRefresh: -1}))
	defer eng.Close()
	db := must(eng.CreateDatabase("test"))
	update(t, db, func(tx *Tx) error {
		_, err := tx.DefineKind(model.Kind{Name: "P", Fields: []model.FieldDef{fd("note", "text")}})
		return err
	})
	for i := range 200 {
		create(t, db, "P", Fields{"note": value.MustText(strings.Repeat("x", 500) + strconv.Itoa(i))})
	}
	dir := eng.databasesDir() // the only database
	before := storageOnDisk(t, fs, dir)
	if m := db.mgr.Store().(compactor).Metrics(); m.LogBytes == 0 {
		t.Fatal("nothing in the log, so the test proves nothing")
	}
	res, err := db.Compact(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	after := storageOnDisk(t, fs, dir)
	if res.BytesBefore != before || res.BytesAfter != after {
		t.Errorf("reported %d → %d, on disk %d → %d", res.BytesBefore, res.BytesAfter, before, after)
	}
	t.Logf("%d → %d bytes", before, after)
}
