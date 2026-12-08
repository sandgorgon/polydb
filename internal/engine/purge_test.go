package engine

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/value"
)

// TestPurgeHistory checks what a purge removes from storage, that the
// large values only purged versions held are collected, and that the log
// hears of a purge only when it commits.
func TestPurgeHistory(t *testing.T) {
	var now atomic.Int64
	now.Store(clock.UnixNano())
	var logged []Purge
	eng := must(Open(Options{Now: func() time.Time { return time.Unix(0, now.Load()).UTC() }, HistorySweep: -1,
		OnPurge: func(p Purge) { logged = append(logged, p) }}))
	defer eng.Close()
	db := must(eng.CreateDatabase("test"))
	update(t, db, func(tx *Tx) error {
		if _, err := tx.DefineKind(model.Kind{Name: "File", History: model.History{On: true},
			Fields: []model.FieldDef{fd("data", "bytes?")}}); err != nil {
			return err
		}
		_, err := tx.DefineKind(model.Kind{Name: "Note", Fields: []model.FieldDef{
			{Name: "text", Type: value.MustParseType("text"), History: model.History{On: true}}}})
		return err
	})
	v1, v2 := blobBytes(1, 40<<10), blobBytes(2, 40<<10)
	file := create(t, db, "File", Fields{"data": v1})
	note := create(t, db, "Note", Fields{"text": value.MustText("a")})
	now.Add(int64(time.Minute))
	update(t, db, func(tx *Tx) error { return tx.Set(file, Fields{"data": v2}) })
	update(t, db, func(tx *Tx) error { return tx.Set(note, Fields{"text": value.MustText("b")}) })

	stored := func(id value.ID) (versions int, life bool) {
		t.Helper()
		err := db.View(func(tx *Tx) error {
			if err := tx.scan(keys.HistoryEntity(id), false, func(_, _ []byte) error { versions++; return nil }); err != nil {
				return err
			}
			l, err := tx.life(id)
			life = l != nil
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	// A rolled-back purge changes nothing and isn't logged.
	tx := db.Begin(TxOptions{User: "ann"})
	if ok, err := tx.PurgeHistory(file); err != nil || !ok {
		t.Fatalf("purge: %v %v", ok, err)
	}
	tx.Rollback()
	if v, _ := stored(file); v != 2 || len(logged) != 0 {
		t.Fatalf("after rollback: %d versions, logged %v", v, logged)
	}

	// Deleted and purged: no versions, no life record, and once collected
	// no blob; the log names the entity and the count, nothing more.
	update(t, db, func(tx *Tx) error {
		if err := tx.Delete(file); err != nil {
			return err
		}
		_, err := tx.PurgeHistory(file)
		return err
	})
	if v, life := stored(file); v != 0 || life {
		t.Fatalf("after purge: %d versions, life record %v", v, life)
	}
	if r := collect(t, db); r.Blobs != 2 {
		t.Fatalf("collected %+v, want both blobs", r)
	}
	if len(logged) != 1 || logged[0].Entity != file || logged[0].Versions != 2 || !logged[0].Deleted ||
		logged[0].Database != "test" || logged[0].Time.IsZero() {
		t.Fatalf("logged %+v", logged)
	}

	// A current entity of a kind without history: its field's history
	// restarts now, and a life record hides it from earlier reads...
	now.Add(int64(time.Minute))
	update(t, db, func(tx *Tx) error { _, err := tx.PurgeHistory(note); return err })
	if v, life := stored(note); v != 1 || !life {
		t.Fatalf("live purge: %d versions, life record %v", v, life)
	}
	if logged[1].Deleted || logged[1].Versions != 2 {
		t.Fatalf("logged %+v", logged[1])
	}
	err := db.View(func(tx *Tx) error {
		_, ok, err := tx.AsOf(must(value.NewTime(clock))).Entity(note)
		if ok {
			t.Error("found as of a time before the purge")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// ...which deleting it removes, though its kind keeps no history.
	update(t, db, func(tx *Tx) error { return tx.Delete(note) })
	if v, life := stored(note); v != 0 || life {
		t.Fatalf("deleted after purge: %d versions, life record %v", v, life)
	}
	// Nothing to purge: no change, no log.
	update(t, db, func(tx *Tx) error {
		ok, err := tx.PurgeHistory(note)
		if ok {
			t.Error("purged nothing, reported something")
		}
		return err
	})
	if len(logged) != 2 {
		t.Fatalf("logged %d purges", len(logged))
	}
}
