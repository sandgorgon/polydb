package engine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
	"github.com/sandgorgon/polydb/value"
)

func intSet(from, to int) value.Set {
	var vs []value.Value
	for i := from; i < to; i++ {
		vs = append(vs, value.Int(i))
	}
	return must(value.NewSet(vs...))
}

func byItem(t *testing.T, db *DB, want int) {
	t.Helper()
	if n, err := db.VerifyItems(); err != nil || n != want {
		t.Errorf("%d collections stored by item, %v; want %d", n, err, want)
	}
}

func defineQ(t *testing.T, db *DB, history bool) {
	t.Helper()
	update(t, db, func(tx *Tx) error {
		_, err := tx.DefineKind(model.Kind{Name: "Q", History: model.History{On: history}, Fields: []model.FieldDef{
			fd("n", "int?"), fd("q", "queue.fifo<int>"), fd("s", "set<int>?"), fd("b", "map<text, bytes>?")}})
		return err
	})
}

// Collections move to items and back at the thresholds, by count and by
// size, and a change to one item writes one item.
func TestItemThresholds(t *testing.T) {
	db := newDB(t)
	defineQ(t, db, false)
	id := create(t, db, "Q", Fields{"s": intSet(0, DefaultItemThreshold)})
	byItem(t, db, 0)
	update(t, db, func(tx *Tx) error { return tx.Set(id, Fields{"s": intSet(0, DefaultItemThreshold+1)}) })
	byItem(t, db, 1)
	update(t, db, func(tx *Tx) error { return tx.Set(id, Fields{"s": intSet(5, DefaultItemThreshold/2+6)}) })
	byItem(t, db, 1)
	update(t, db, func(tx *Tx) error { return tx.Set(id, Fields{"s": intSet(5, DefaultItemThreshold/2+5)}) })
	byItem(t, db, 0)

	big, _ := value.NewBytes(make([]byte, 40<<10), "")
	entry := func(k string) value.Map { return must(value.MapOfText(map[string]value.Value{k: big})) }
	update(t, db, func(tx *Tx) error { return tx.Set(id, Fields{"b": entry("a")}) })
	byItem(t, db, 0)
	update(t, db, func(tx *Tx) error {
		return tx.Set(id, Fields{"b": must(value.MapOfText(map[string]value.Value{"a": big, "b": big}))})
	})
	byItem(t, db, 1)

	for i := range 1500 {
		update(t, db, func(tx *Tx) error { return tx.Push(id, "q", value.Int(i), 0) })
	}
	byItem(t, db, 2)
	written := func(fn func(tx *Tx) error) (items int) {
		t.Helper()
		db.mgr.OnCommit(func(_ uint64, ks [][]byte) {
			for _, k := range ks {
				if k[0] == keys.PrefixItem {
					items++
				}
			}
		})
		defer db.mgr.OnCommit(db.notify)
		update(t, db, fn)
		return items
	}
	if n := written(func(tx *Tx) error { return tx.Push(id, "q", value.Int(1), 0) }); n != 1 {
		t.Errorf("a push wrote %d items", n)
	}
	if n := written(func(tx *Tx) error { _, err := tx.Pop(id, "q", 3); return err }); n != 3 {
		t.Errorf("a pop of 3 wrote %d items", n)
	}
	if n := written(func(tx *Tx) error { return tx.Set(id, Fields{"n": value.Int(1)}) }); n != 0 {
		t.Errorf("a change to another field wrote %d items", n)
	}
	if n := written(func(tx *Tx) error {
		return tx.Set(id, Fields{"b": must(value.MapOfText(map[string]value.Value{"a": big, "b": big, "c": txtBytes("x")}))})
	}); n != 1 {
		t.Errorf("setting a map with one new entry wrote %d items", n)
	}
	// Popped in order, through the move back to one record.
	for want := 3; ; {
		var vs []value.Value
		update(t, db, func(tx *Tx) (err error) { vs, err = tx.Pop(id, "q", 7); return err })
		if len(vs) == 0 {
			if want != 1501 {
				t.Errorf("the queue ended at %d", want)
			}
			break
		}
		for _, v := range vs {
			if want < 1500 && v != value.Int(want) {
				t.Fatalf("popped %s, want %d", v, want)
			}
			want++
		}
	}
	byItem(t, db, 1)
	update(t, db, func(tx *Tx) error { return tx.Unset(id, "b") })
	byItem(t, db, 0)
}

func txtBytes(s string) value.Bytes { return must(value.NewBytes([]byte(s), "")) }

// Two transactions changing one collection conflict, as for a small one.
func TestItemsConflict(t *testing.T) {
	db := newDB(t)
	defineQ(t, db, false)
	id := create(t, db, "Q", Fields{"s": intSet(0, 2000)})
	a, b := db.Begin(TxOptions{}), db.Begin(TxOptions{})
	for i, tx := range []*Tx{a, b} {
		ok, err := tx.EditItems(id, "s", func(e *ItemEdit) error { return e.Put([]value.Value{value.Int(5000 + i)}, nil) })
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if err := a.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := b.Commit(); !IsConflict(err) {
		t.Errorf("the second commit: %v", err)
	}
	byItem(t, db, 1)
}

// History keeps whole versions of a collection stored by item, and the
// past reads right after it changes and after its entity is deleted.
func TestItemsHistory(t *testing.T) {
	// The database reads the clock in the background too.
	var now atomic.Pointer[time.Time]
	now.Store(&clock)
	eng := must(Open(Options{Now: func() time.Time { return *now.Load() }, HistorySweep: -1, StatsRefresh: -1, ItemThreshold: 4}))
	defer eng.Close()
	db := must(eng.CreateDatabase("d"))
	defineQ(t, db, true)
	id := create(t, db, "Q", Fields{"s": intSet(0, 10)})
	var times []time.Time
	step := func(fn func(tx *Tx) error) {
		t.Helper()
		times = append(times, *now.Load())
		next := now.Load().Add(time.Minute)
		now.Store(&next)
		update(t, db, fn)
	}
	for i := range 8 {
		step(func(tx *Tx) error { return tx.Push(id, "q", value.Int(i), 0) })
	}
	step(func(tx *Tx) error { _, err := tx.Pop(id, "q", 2); return err })
	step(func(tx *Tx) error { return tx.Set(id, Fields{"s": intSet(3, 20)}) })
	step(func(tx *Tx) error {
		_, err := tx.EditItems(id, "s", func(e *ItemEdit) error { return e.Remove([]value.Value{value.Int(7)}) })
		return err
	})
	byItem(t, db, 2)
	step(func(tx *Tx) error { return tx.Delete(id) })
	byItem(t, db, 0)
	times = append(times, *now.Load())
	check := func(at int, field, want string) {
		t.Helper()
		db.View(func(tx *Tx) error {
			v, _, err := tx.AsOf(must(value.NewTime(times[at]))).Field(id, field)
			if err != nil || v.String() != want {
				t.Errorf("%s at step %d: %v, %v; want %s", field, at, v, err, want)
			}
			return nil
		})
	}
	check(0, "q", "[]")
	check(3, "q", "[0, 1, 2]")
	check(8, "q", "[0, 1, 2, 3, 4, 5, 6, 7]")
	check(9, "q", "[2, 3, 4, 5, 6, 7]")
	check(9, "s", "{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}")
	check(11, "s", "{3, 4, 5, 6, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}")

	// Turning history on, and purging it, record the whole values.
	db2 := must(eng.CreateDatabase("e"))
	defineQ(t, db2, false)
	id = create(t, db2, "Q", Fields{"s": intSet(0, 10)})
	update(t, db2, func(tx *Tx) error {
		return tx.AlterKind("Q", func(k *model.Kind) error { k.History.On = true; return nil })
	})
	update(t, db2, func(tx *Tx) error { _, err := tx.PurgeHistory(id); return err })
	db2.View(func(tx *Tx) error {
		vs, err := tx.FieldHistory(id, "s")
		if err != nil || len(vs) != 1 || vs[0].Value.(value.Set).Len() != 10 {
			t.Errorf("history after a purge: %v, %v", vs, err)
		}
		return nil
	})
}

// A data directory moves to format 2 with its first collection stored by
// item, and not before; so does a backup. Both read back.
func TestItemsFormat(t *testing.T) {
	ctx := context.Background()
	fs := vfs.NewMem()
	eng := openDisk(t, fs, "/data")
	format := func(e *Engine) string { s, _, _ := e.sysGet("format"); return s }
	db := must(eng.CreateDatabase("d"))
	defineQ(t, db, false)
	id := create(t, db, "Q", Fields{"s": intSet(0, 100)})
	if info := must(db.Backup(ctx, fs, "/b1")); info.Format != 1 || format(eng) != "1" {
		t.Errorf("format %s, backup %d before any collection is stored by item", format(eng), info.Format)
	}
	update(t, db, func(tx *Tx) error { return tx.Set(id, Fields{"s": intSet(0, 3000)}) })
	if info := must(db.Backup(ctx, fs, "/b2")); info.Format != 2 || format(eng) != "2" {
		t.Errorf("format %s, backup %d after", format(eng), info.Format)
	}
	eng.Close()
	eng = openDisk(t, fs, "/data")
	byItem(t, must(eng.Database("d")), 1)
	eng.Close()

	eng = openDisk(t, fs, "/other")
	defer eng.Close()
	if _, _, err := eng.RestoreDatabase(ctx, "one", fs, "/b1"); err != nil || format(eng) != "1" {
		t.Errorf("restoring format 1: %v, now %s", err, format(eng))
	}
	two, _, err := eng.RestoreDatabase(ctx, "two", fs, "/b2")
	if err != nil || format(eng) != "2" {
		t.Fatalf("restoring format 2: %v, now %s", err, format(eng))
	}
	byItem(t, two, 1)
	if got := get(t, two, id).Value("s"); !value.Equal(got, intSet(0, 3000)) {
		t.Errorf("restored %s", got)
	}

	// A later format is refused, as earlier versions refuse this one.
	if err := eng.sysApply(func(b *storage.Batch) { b.Set([]byte("format"), []byte("3")) }); err != nil {
		t.Fatal(err)
	}
	eng.Close()
	if _, err := Open(Options{Dir: "/other", FS: fs}); err == nil || !strings.Contains(err.Error(), "format 3") {
		t.Errorf("opening format 3: %v", err)
	}
}

// Entities with collections read, whole and by field, while a background
// alter is rewriting their kind, and collections stored by item convert.
func TestAlterCollections(t *testing.T) {
	var hold atomic.Bool
	hold.Store(true)
	alterHook = func(phase string, _ int64) error {
		if hold.Load() && phase == alterRewriting {
			return fmt.Errorf("held for the test")
		}
		return nil
	}
	retry := alterRetry
	alterRetry = 10 * time.Millisecond
	defer func() { alterHook, alterRetry = nil, retry }()

	eng := must(Open(Options{Now: func() time.Time { return clock }, HistorySweep: -1, StatsRefresh: -1, ItemThreshold: 5}))
	defer eng.Close()
	db := must(eng.CreateDatabase("d"))
	update(t, db, func(tx *Tx) error {
		_, err := tx.DefineKind(model.Kind{Name: "C", Fields: []model.FieldDef{
			fd("l", "list<int>"), fd("s", "set<int>"), fd("m", "map<text, int>"), fd("q", "queue.fifo<int>"), fd("n", "int")}})
		return err
	})
	var ids []value.ID
	update(t, db, func(tx *Tx) error {
		for i := range syncBuildLimit + 1 {
			m := must(value.MapOfText(map[string]value.Value{"a": value.Int(i)}))
			id, err := tx.Create("C", Fields{"l": must(value.NewList(value.Int(i))), "s": intSet(0, i%10), "m": m, "n": value.Int(i)})
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	update(t, db, func(tx *Tx) error {
		return tx.AlterKind("C", func(k *model.Kind) error {
			k.Fields[1], k.Fields[4] = fd("s", "set<decimal>"), fd("n", "decimal")
			return nil
		})
	})
	waitFor(t, func() bool { _, ok := db.rewriting(must(db.kindID("C"))); return ok })
	check := func() {
		t.Helper()
		err := db.View(func(tx *Tx) error {
			for i, id := range ids[:20] {
				e, err := tx.Get(id)
				if err != nil {
					return err
				}
				for _, name := range []string{"l", "s", "m", "q", "n"} {
					_, v, items, _, err := tx.EntityItems(id, name)
					if err != nil {
						return err
					}
					if items != nil {
						if items.Len() != e.Value(name).(value.Set).Len() {
							t.Errorf("%s has %d items, not %s", name, items.Len(), e.Value(name))
						}
					} else if v.String() != e.Value(name).String() {
						t.Errorf("%s is %s by field and %s in the entity", name, v, e.Value(name))
					}
				}
				s := e.Value("s").(value.Set)
				if s.Len() != i%10 || s.Len() > 0 && s.Values()[0].Code() != value.CodeDecimal {
					t.Errorf("entity %d: s is %s", i, s)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check()
	hold.Store(false)
	if err := db.WaitAlters(t.Context()); err != nil {
		t.Fatal(err)
	}
	check()
	if n, err := db.VerifyItems(); err != nil || n == 0 {
		t.Errorf("%d stored by item, %v", n, err)
	}
}

func (db *DB) kindID(name string) (value.ID, error) {
	k, ok := db.Catalog().Kind(name)
	if !ok {
		return value.ID{}, errorf(CodeNotFound, "no kind %s", name)
	}
	return k.ID, nil
}

// A crash at any moment leaves queues, sets and their records agreeing,
// with every acknowledged change there: each transaction pushes a number
// and adds it to a set.
func TestCrashItems(t *testing.T) {
	iters := 12
	if testing.Short() {
		iters = 3
	}
	rng := rand.New(rand.NewPCG(31, 32))
	for iter := range iters {
		mem := vfs.NewMem()
		o := crashOptions(mem)
		o.ItemThreshold = 20
		eng := must(Open(o))
		db := must(eng.CreateDatabase("d"))
		defineQ(t, db, false)
		id := create(t, db, "Q", Fields{"s": intSet(0, 0)})
		var acked atomic.Int64
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; ; i++ {
				err := db.Update(func(tx *Tx) error {
					if err := tx.Push(id, "q", value.Int(i), 0); err != nil {
						return err
					}
					if i%3 == 2 { // and pop one for each three, more at times
						if _, err := tx.Pop(id, "q", 1+(i%40)/39*30); err != nil {
							return err
						}
					}
					ok, err := tx.EditItems(id, "s", func(e *ItemEdit) error { return e.Put([]value.Value{value.Int(i)}, nil) })
					if ok || err != nil {
						return err
					}
					return tx.Set(id, Fields{"s": intSet(0, i+1)})
				})
				if err != nil {
					return // the crash
				}
				acked.Store(int64(i + 1))
			}
		}()
		time.Sleep(time.Duration(5+rng.IntN(60)) * time.Millisecond)
		n := int(acked.Load())
		crashed := mem.Crash(rand.New(rand.NewPCG(uint64(iter), 7)))
		eng.Close()
		<-done

		o.FS = crashed
		eng2, err := Open(o)
		if err != nil {
			t.Fatalf("iteration %d: reopen: %v", iter, err)
		}
		db2 := must(eng2.Database("d"))
		c, err := db2.VerifyItems()
		if err != nil {
			t.Fatalf("iteration %d: %v", iter, err)
		}
		e := get(t, db2, id)
		s, q := e.Value("s").(value.Set), e.Value("q").(value.Queue).Items()
		t.Logf("iteration %d: %d acknowledged, %d found, %d queued, %d collections by item", iter, n, s.Len(), len(q), c)
		if s.Len() < n || !value.Equal(s, intSet(0, s.Len())) {
			t.Fatalf("iteration %d: %d acknowledged, but the set is %s", iter, n, s)
		}
		for i, v := range q { // the newest, in order
			if v != value.Int(s.Len()-len(q)+i) {
				t.Fatalf("iteration %d: the queue is %v", iter, q)
			}
		}
		update(t, db2, func(tx *Tx) error { return tx.Push(id, "q", value.Int(0), 0) })
		eng2.Close()
	}
}
