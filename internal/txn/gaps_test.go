package txn

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/internal/storage/lsm"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
)

// Transactions that take keys from the front of a range and put some
// back, anywhere, always read what a plain scan of their snapshot gives,
// with gaps remembered and dropped on the way.
func TestGapsMatchScan(t *testing.T) {
	s, err := lsm.Open(lsm.Options{FS: vfs.NewMem(), Dir: "db"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := NewManager(s)
	rng := rand.New(rand.NewPCG(5, 1))
	key := func(i int) []byte { return fmt.Appendf(nil, "q%05d", i) }
	tx := m.Begin(false)
	for i := range 3000 {
		tx.Set(key(i), []byte("x"))
	}
	if _, err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	read := func(it storage.Iterator, n int) (out []string) {
		defer it.Close()
		for len(out) < n && it.Next() {
			out = append(out, string(it.Key()))
		}
		if err := it.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	los := [][]byte{[]byte("q"), key(500), key(1500)}
	hi := []byte("r")
	var open []*Txn
	used := 0
	for i := range 4000 {
		if len(open) < 6 {
			switch rng.IntN(3) {
			case 0:
				open = append(open, m.Begin(false))
			case 1:
				open = append(open, m.BeginLatest())
			default:
				open = append(open, m.Begin(true))
			}
		}
		at := rng.IntN(len(open))
		tx := open[at]
		lo := los[rng.IntN(len(los))]
		opts := storage.IterOptions{Lower: lo, Upper: hi}
		if string(m.gaps.after(lo, tx.Seq())) != string(lo) {
			used++
		}
		n := 1 + rng.IntN(30)
		got, want := read(tx.snapIter(opts), n), read(tx.snap.Iter(opts), n)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("step %d, from %s at %d: %v, want %v", i, lo, tx.Seq(), got, want)
		}
		if tx.ReadOnly() {
			tx.Rollback()
		} else {
			for _, k := range got {
				tx.Delete([]byte(k))
			}
			if rng.IntN(8) == 0 {
				tx.Set(key(rng.IntN(3000)), []byte("back"))
			}
			if rng.IntN(3) > 0 {
				continue // commit it later, others first
			}
			tx.Commit() // a conflict is fine
		}
		open = append(open[:at], open[at+1:]...)
	}
	for _, tx := range open {
		tx.Rollback()
	}
	if used < 100 {
		t.Errorf("only %d reads used a gap", used)
	}
}

// A transaction from BeginLatest sees commits that aren't durable yet,
// and one that only reads waits for them.
func TestBeginLatest(t *testing.T) {
	s, err := lsm.Open(lsm.Options{FS: vfs.NewMem(), Dir: "db"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := NewManager(s)
	k := []byte("k")
	for i := range 50 {
		a := m.BeginLatest()
		a.Set(k, fmt.Appendf(nil, "%d", i))
		var b *Txn
		if _, err := a.CommitOrdered(func() { b = m.BeginLatest() }); err != nil {
			t.Fatal(err)
		}
		if v, _, _ := b.Get(k); string(v) != fmt.Sprint(i) {
			t.Fatalf("read %s, want %d", v, i)
		}
		if seq, err := b.Commit(); err != nil || s.Seq() < seq {
			t.Fatalf("commit at %d, visible %d: %v", seq, s.Seq(), err)
		}
	}
}
