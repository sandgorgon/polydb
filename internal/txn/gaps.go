package txn

import (
	"bytes"
	"sync"
	"sync/atomic"

	"github.com/sandgorgon/polydb/internal/storage"
)

// Gaps. A range used as a queue, such as an index on a task's status,
// is read from the front and emptied from the front: deleted keys pile up
// there until compaction, and every read steps over all of them, so a
// queue would slow down with each item taken. The Manager remembers the
// empty stretches that reads found at the start of their range, and
// later reads of the same range start after them.

// A gap says that as of snapshot seq no key in [lo, hi) existed, and that
// no commit since has written one.
type gap struct {
	lo, hi []byte
	seq    uint64
}

const (
	maxGaps = 64 // the oldest is dropped
	minGap  = 64 // dead keys worth remembering
)

type gaps struct {
	n    atomic.Int32 // len(list), to skip the lock when there are none
	mu   sync.Mutex
	list []gap
}

// skipper is implemented by snapshot iterators that count the dead keys
// they stepped over.
type skipper interface{ Skipped() int }

// after returns where a read of [lo, …) at snapshot seq can start.
func (g *gaps) after(lo []byte, seq uint64) []byte {
	if g.n.Load() == 0 {
		return lo
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.list {
		if p.seq <= seq && bytes.Equal(p.lo, lo) {
			return p.hi
		}
	}
	return lo
}

// add remembers a gap. Manager.mu must be held.
func (g *gaps) add(p gap) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range g.list {
		if bytes.Equal(g.list[i].lo, p.lo) {
			g.list[i] = p
			return
		}
	}
	if len(g.list) == maxGaps {
		g.list = append(g.list[:0], g.list[1:]...)
	}
	g.list = append(g.list, p)
	g.n.Store(int32(len(g.list)))
}

// written drops the gaps that t, which is committing, writes a key in.
// Manager.mu must be held, so that a snapshot that sees the key is taken
// after the gap is gone.
func (g *gaps) written(t *Txn, keys [][]byte) {
	if g.n.Load() == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	live := g.list[:0]
	for _, p := range g.list {
		if !anyKey(keys, span{p.lo, p.hi}, func(k []byte) bool { return !t.writes[string(k)].del }) {
			live = append(live, p)
		}
	}
	clear(g.list[len(live):])
	g.list = live
	g.n.Store(int32(len(live)))
}

// anyKey reports whether ok holds for a key of sorted keys in s.
func anyKey(keys [][]byte, s span, ok func([]byte) bool) bool {
	for i := searchKeys(keys, s.lo); i < len(keys) && s.has(keys[i]); i++ {
		if ok(keys[i]) {
			return true
		}
	}
	return false
}

// noteGap remembers that t's snapshot holds nothing in [lo, hi), which a
// read found by stepping over many dead keys. Only a read-write
// transaction can tell whether a commit since its snapshot wrote there:
// the log keeps what active ones may conflict with.
func (t *Txn) noteGap(lo, hi []byte) {
	if t.readOnly || t.done || hi == nil || bytes.Compare(lo, hi) >= 0 {
		return
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	s := span{bytes.Clone(nonNil(lo)), bytes.Clone(hi)}
	for _, rec := range m.log {
		if rec.seq > t.snap.Seq() && anyKey(rec.keys, s, func([]byte) bool { return true }) {
			return
		}
	}
	m.gaps.add(gap{lo: s.lo, hi: s.hi, seq: t.snap.Seq()})
}

// snapIter iterates over the snapshot, starting after a known gap and
// remembering one it finds.
func (t *Txn) snapIter(opts storage.IterOptions) storage.Iterator {
	if opts.Reverse || opts.Lower == nil {
		return t.snap.Iter(opts)
	}
	lo := opts.Lower
	opts.Lower = t.m.gaps.after(lo, t.snap.Seq())
	if opts.Upper != nil && bytes.Compare(opts.Lower, opts.Upper) > 0 {
		opts.Lower = opts.Upper
	}
	it := t.snap.Iter(opts)
	if _, ok := it.(skipper); !ok || t.readOnly {
		return it
	}
	return &gapIter{Iterator: it, t: t, lo: lo, hi: opts.Upper}
}

type gapIter struct {
	storage.Iterator
	t      *Txn
	lo, hi []byte
	moved  bool
}

func (g *gapIter) Next() bool {
	ok := g.Iterator.Next()
	if !g.moved {
		g.moved = true
		if g.Iterator.(skipper).Skipped() >= minGap && g.Iterator.Err() == nil {
			hi := g.hi
			if ok {
				hi = g.Key()
			}
			g.t.noteGap(g.lo, hi)
		}
	}
	return ok
}
