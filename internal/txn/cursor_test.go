package txn

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/internal/storage/lsm"
	"github.com/sandgorgon/polydb/internal/storage/mem"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
)

// A cursor reads what Get does, whatever the order of the keys: dense
// and sparse ascending runs, repeats, jumps back, missing keys, and
// writes of the transaction's own in the middle of a walk.
func TestCursorMatchesGet(t *testing.T) {
	stores := map[string]func() storage.Store{
		"mem": func() storage.Store { return mem.New() },
		"lsm": func() storage.Store {
			s, err := lsm.Open(lsm.Options{FS: vfs.NewMem(), Dir: "d"})
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			s := open()
			defer s.Close()
			m := NewManager(s)
			rng := rand.New(rand.NewPCG(3, 4))
			const n = 3000
			key := func(i int) []byte { return fmt.Appendf(nil, "k%06d", i) }
			tx := m.Begin(false)
			for i := range n {
				if i%7 != 0 {
					tx.Set(key(i), fmt.Appendf(nil, "v%d", i))
				}
			}
			tx.Set([]byte("l"), []byte("after")) // past the cursor's section
			commit(t, tx)

			walked := false
			for round := range 20 {
				tx := m.Begin(false)
				c := tx.Cursor()
				// Commits by others don't show.
				other := m.Begin(false)
				other.Set(key(rng.IntN(n)), fmt.Appendf(nil, "other%d", round))
				commit(t, other)
				at := 0
				for range 2000 {
					switch r := rng.IntN(1000); {
					case r < 3:
						at = rng.IntN(n) // a jump
					case r < 6:
						tx.Set(key(at+rng.IntN(5)), []byte("own"))
					case r < 9:
						tx.Delete(key(at + rng.IntN(5)))
					case r < 10:
						tx.DeleteRange(key(at+2), key(at+9))
					case r < 20: // the same key again
					case round%3 == 0:
						at += 1 + rng.IntN(60) // sparse
					default:
						at += 1 + rng.IntN(3)
					}
					if at >= n+20 {
						at = 0
					}
					k := key(at)
					v, ok, err := c.Get(k)
					wv, wok, werr := tx.Get(k)
					if string(v) != string(wv) || ok != wok || err != nil || werr != nil {
						t.Fatalf("round %d %s: %q %v %v, want %q %v %v", round, k, v, ok, err, wv, wok, werr)
					}
					walked = walked || c.it != nil
				}
				if round%2 == 0 {
					tx.Rollback()
				} else if _, err := tx.Commit(); err != nil && !errors.Is(err, ErrConflict) {
					t.Fatal(err)
				}
				if c.it != nil {
					t.Fatal("the cursor outlived its transaction")
				}
				if _, _, err := c.Get(key(1)); err != ErrDone {
					t.Fatalf("after the end: %v", err)
				}
			}
			if !walked {
				t.Error("no cursor ever walked")
			}
		})
	}
}
