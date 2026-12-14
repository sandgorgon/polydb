package lsm

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
)

// A scan of keys with many versions each, spread over memtables and
// tables, finds at every snapshot what Get does.
func TestScanManyVersions(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 9))
	s, err := Open(Options{FS: vfs.NewMem(), Dir: "db"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := func(i int) []byte { return fmt.Appendf(nil, "k%d", i) } // k1 is a prefix of k10
	var snaps []storage.Snapshot
	for i := range 3000 {
		var b storage.Batch
		k := key(rng.IntN(4) * rng.IntN(5)) // few keys, some much hotter
		switch rng.IntN(12) {
		case 0:
			b.Delete(k)
		case 1:
			b.DeleteRange(k, append(k, 'z'))
		default:
			b.Set(k, fmt.Appendf(nil, "v%d", i))
		}
		if _, err := s.Apply(&b); err != nil {
			t.Fatal(err)
		}
		if i%300 == 299 {
			snaps = append(snaps, s.Snapshot())
		}
		if i%700 == 699 {
			if err := s.Flush(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sn := range snaps {
		for _, reverse := range []bool{false, true} {
			got := map[string]string{}
			it := sn.Iter(storage.IterOptions{Reverse: reverse})
			for it.Next() {
				got[string(it.Key())] = string(it.Value())
			}
			if err := it.Err(); err != nil {
				t.Fatal(err)
			}
			it.Close()
			want := map[string]string{}
			for i := range 13 {
				v, ok, err := sn.Get(key(i))
				if err != nil {
					t.Fatal(err)
				}
				if ok {
					want[string(key(i))] = string(v)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("snapshot %d, reverse %v: scan %v, Get %v", sn.Seq(), reverse, got, want)
			}
		}
		sn.Release()
	}
}
