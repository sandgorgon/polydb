// Package txn implements snapshot-isolation transactions over a
// storage.Store (spec/rhizome.md §9).
//
// A transaction reads from the snapshot taken when it began, plus its own
// buffered writes. At commit it is checked against every transaction that
// committed after it began:
//
//   - Write-write conflicts: if both wrote the same key, the later commit
//     fails with ErrConflict ("first committer wins").
//   - Guarded reads: keys and ranges registered with Guard must not have
//     been written by those transactions. Callers guard the reads that a
//     constraint check depends on (a uniqueness lookup, a scan for
//     relations before a delete), which prevents the write skew snapshot
//     isolation would otherwise allow.
//
// Commits are serialized by the Manager and applied as one storage batch.
package txn

import (
	"bytes"
	"errors"
	"maps"
	"math"
	"slices"
	"sync"

	"github.com/sandgorgon/polydb/internal/storage"
)

// Errors returned by transactions.
var (
	// ErrConflict means another transaction committed a conflicting change
	// first. The transaction can be retried from the start.
	ErrConflict = errors.New("txn: conflict with a concurrent transaction")
	ErrReadOnly = errors.New("txn: transaction is read-only")
	ErrDone     = errors.New("txn: transaction already committed or rolled back")
)

// Conflict is the error a conflicting commit fails with; it wraps
// ErrConflict. Key is a key both transactions touched, which tells apart
// conflicts over different data.
type Conflict struct{ Key []byte }

func (*Conflict) Error() string { return ErrConflict.Error() }
func (*Conflict) Unwrap() error { return ErrConflict }

// span is a key range [lo, hi); hi nil means unbounded.
type span struct{ lo, hi []byte }

func (s span) has(k []byte) bool { return storage.InRange(k, s.lo, s.hi) }

func (s span) overlaps(o span) bool {
	return (s.hi == nil || bytes.Compare(o.lo, s.hi) < 0) && (o.hi == nil || bytes.Compare(s.lo, o.hi) < 0)
}

// commitRecord is what a committed transaction wrote.
type commitRecord struct {
	seq    uint64
	keys   [][]byte
	ranges []span
}

// Manager runs transactions on one store. It is safe for concurrent use.
type Manager struct {
	store storage.Store

	mu     sync.Mutex
	log    []commitRecord  // commits that active transactions may conflict with
	active map[*Txn]uint64 // read-write transactions and their start seq
	open   map[*Txn]uint64 // every open transaction and its snapshot's seq
	hook   func(seq uint64, keys [][]byte)
	gaps   gaps // gaps.go
}

// NewManager returns a transaction manager for s.
func NewManager(s storage.Store) *Manager {
	return &Manager{store: s, active: map[*Txn]uint64{}, open: map[*Txn]uint64{}}
}

// Store returns the underlying store.
func (m *Manager) Store() storage.Store { return m.store }

// OnCommit sets a function called after each commit with the keys it
// wrote (not including range deletions). It is called outside the
// manager's lock, in commit order per key but possibly concurrently.
func (m *Manager) OnCommit(fn func(seq uint64, keys [][]byte)) {
	m.mu.Lock()
	m.hook = fn
	m.mu.Unlock()
}

// Begin starts a transaction.
func (m *Manager) Begin(readOnly bool) *Txn {
	return m.begin(readOnly, m.store.Snapshot)
}

// BeginLatest starts a read-write transaction that also sees commits
// still being made durable. It conflicts far less than one from Begin
// when many transactions change the same keys, each seeing the one before
// it without waiting for its sync. The caller must not act on what it
// read, not even to report an error, before Commit or Settle returns nil.
func (m *Manager) BeginLatest() *Txn {
	if l, ok := m.store.(storage.Later); ok {
		t := m.begin(false, l.Latest)
		t.later = l
		return t
	}
	return m.Begin(false)
}

func (m *Manager) begin(readOnly bool, snap func() storage.Snapshot) *Txn {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &Txn{m: m, snap: snap(), readOnly: readOnly, writes: map[string]*entry{}}
	if !readOnly {
		m.active[t] = t.snap.Seq()
	}
	m.open[t] = t.snap.Seq()
	return t
}

// Oldest returns the sequence number of the oldest snapshot an open
// transaction reads, or math.MaxUint64 if none is open. Data that only
// snapshots older than this could read can be removed.
func (m *Manager) Oldest() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	oldest := uint64(math.MaxUint64)
	for _, s := range m.open {
		oldest = min(oldest, s)
	}
	return oldest
}

// finish removes t from the active set and drops log records no active
// transaction can conflict with. m.mu must be held.
func (m *Manager) finish(t *Txn) {
	delete(m.active, t)
	delete(m.open, t)
	oldest := m.store.Seq()
	for _, s := range m.active {
		oldest = min(oldest, s)
	}
	i := 0
	for i < len(m.log) && m.log[i].seq <= oldest {
		i++
	}
	m.log = slices.Delete(m.log, 0, i)
}

// entry is a buffered write.
type entry struct {
	val []byte
	del bool
}

// Txn is one transaction. It is not safe for concurrent use.
type Txn struct {
	m        *Manager
	snap     storage.Snapshot
	readOnly bool
	done     bool
	err      error // first error from a write call, returned by Commit

	writes     map[string]*entry
	ranges     []span     // range deletions
	runs       [][]string // buffered keys in sorted runs, largest first (put)
	pend       []string   // buffered keys added since the last run was made
	pendSorted bool
	guards     []span              // guarded ranges
	points     map[string]struct{} // guarded single keys

	cursors []*Cursor
	later   storage.Later // set by BeginLatest, if its snapshot may not be durable
}

// Settle waits until everything the transaction could read is durable. It
// may be called after Rollback.
func (t *Txn) Settle() error {
	if t.later == nil {
		return nil
	}
	return t.later.WaitVisible(t.snap.Seq())
}

// Seq returns the sequence number of the snapshot the transaction reads.
func (t *Txn) Seq() uint64 { return t.snap.Seq() }

// ReadOnly reports whether the transaction is read-only.
func (t *Txn) ReadOnly() bool { return t.readOnly }

// Get reads key, seeing the transaction's own writes.
func (t *Txn) Get(key []byte) ([]byte, bool, error) {
	if t.done {
		return nil, false, ErrDone
	}
	if e, ok := t.writes[string(key)]; ok {
		if e.del {
			return nil, false, nil
		}
		return e.val, true, nil
	}
	if t.rangeDeleted(key) {
		return nil, false, nil
	}
	return t.snap.Get(key)
}

func (t *Txn) rangeDeleted(k []byte) bool {
	for _, r := range t.ranges {
		if r.has(k) {
			return true
		}
	}
	return false
}

func (t *Txn) writable() bool {
	switch {
	case t.done:
		t.fail(ErrDone)
	case t.readOnly:
		t.fail(ErrReadOnly)
	default:
		return true
	}
	return false
}

func (t *Txn) fail(err error) {
	if t.err == nil {
		t.err = err
	}
}

func (t *Txn) put(key []byte, e *entry) {
	k := string(key)
	if _, ok := t.writes[k]; !ok {
		t.pend = append(t.pend, k)
		t.pendSorted = false
		if len(t.pend) > maxPending {
			t.pushRun()
		}
	}
	t.writes[k] = e
}

// The buffered keys are kept in sorted runs, with the keys added since
// the last run in pend. A run is made of every maxPending new keys, and
// runs of similar size are merged, like a binary counter, so each key is
// copied about log(n) times however many the transaction writes, and a
// scan costs a search in each of the few runs and the keys in its range,
// not a sort of every key the transaction wrote.
const maxPending = 512

func (t *Txn) sortPending() {
	if !t.pendSorted {
		slices.Sort(t.pend)
		t.pendSorted = true
	}
}

// pushRun makes pend a run, merging it with the runs before it while
// they are no more than twice its size.
func (t *Txn) pushRun() {
	if len(t.pend) == 0 {
		return
	}
	t.sortPending()
	run := slices.Clone(t.pend)
	t.pend = t.pend[:0]
	for n := len(t.runs); n > 0 && len(t.runs[n-1]) <= 2*len(run); n = len(t.runs) {
		run = mergeSorted(t.runs[n-1], run)
		t.runs = t.runs[:n-1]
	}
	t.runs = append(t.runs, run)
}

// mergePending merges every buffered key into one run.
func (t *Txn) mergePending() {
	t.pushRun()
	for len(t.runs) > 1 {
		n := len(t.runs)
		t.runs = append(t.runs[:n-2], mergeSorted(t.runs[n-2], t.runs[n-1]))
	}
}

// mergeSorted merges two sorted slices of distinct keys.
func mergeSorted(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		if j == len(b) || (i < len(a) && a[i] < b[j]) {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	return out
}

// keysIn returns the buffered keys in [lo, hi) (nil: unbounded), sorted.
func (t *Txn) keysIn(lo, hi []byte) []string {
	t.sortPending()
	span := func(ks []string) []string {
		a, b := 0, len(ks)
		if lo != nil {
			a, _ = slices.BinarySearch(ks, string(lo))
		}
		if hi != nil {
			b, _ = slices.BinarySearch(ks, string(hi))
		}
		if a >= b {
			return nil
		}
		return ks[a:b]
	}
	var out []string
	for _, r := range t.runs {
		out = mergeSorted(out, span(r))
	}
	return mergeSorted(out, span(t.pend))
}

// Set buffers a write of value to key. Errors (a read-only or finished
// transaction) are reported by Commit.
func (t *Txn) Set(key, value []byte) {
	if t.writable() {
		t.put(key, &entry{val: bytes.Clone(nonNil(value))})
	}
}

// Delete buffers a deletion of key.
func (t *Txn) Delete(key []byte) {
	if t.writable() {
		t.put(key, &entry{del: true})
	}
}

// DeleteRange buffers a deletion of every key in [lo, hi); nil hi is
// unbounded.
func (t *Txn) DeleteRange(lo, hi []byte) {
	if !t.writable() {
		return
	}
	s := span{bytes.Clone(nonNil(lo)), bytes.Clone(hi)}
	t.ranges = append(t.ranges, s)
	for k, e := range t.writes {
		if s.has([]byte(k)) {
			e.val, e.del = nil, true
		}
	}
}

func nonNil(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// Guard registers a read of [lo, hi) whose result the transaction relies
// on: the commit fails with ErrConflict if a transaction that committed
// after this one began wrote any key in the range. nil hi is unbounded.
func (t *Txn) Guard(lo, hi []byte) {
	if !t.readOnly {
		t.guards = append(t.guards, span{bytes.Clone(nonNil(lo)), bytes.Clone(hi)})
	}
}

// GuardKey guards a single key.
func (t *Txn) GuardKey(key []byte) {
	if !t.readOnly {
		if t.points == nil {
			t.points = map[string]struct{}{}
		}
		t.points[string(key)] = struct{}{}
	}
}

// Rollback discards the transaction. It is safe to call after Commit.
func (t *Txn) Rollback() {
	if t.done {
		return
	}
	t.done = true
	t.closeCursors()
	t.snap.Release()
	t.m.mu.Lock()
	t.m.finish(t)
	t.m.mu.Unlock()
}

// Commit applies the transaction's writes atomically and returns the
// commit's sequence number. A read-only transaction, or one with no writes,
// commits without writing and returns its snapshot's sequence number.
func (t *Txn) Commit() (uint64, error) { return t.CommitOrdered(nil) }

// CommitOrdered is Commit, and calls ordered, if not nil, when the commit
// has its place in the order but may not be durable yet: a transaction
// from BeginLatest that starts then sees it. It isn't called if the
// commit conflicts or writes nothing.
func (t *Txn) CommitOrdered(ordered func()) (uint64, error) {
	if t.done {
		return 0, ErrDone
	}
	if t.err != nil {
		t.Rollback()
		return 0, t.err
	}
	if t.readOnly || (len(t.writes) == 0 && len(t.ranges) == 0) {
		seq := t.snap.Seq()
		t.Rollback()
		return seq, t.Settle()
	}
	t.done = true
	t.closeCursors()
	defer t.snap.Release()

	var b storage.Batch
	for _, r := range t.ranges {
		b.DeleteRange(r.lo, r.hi)
	}
	keys := make([][]byte, 0, len(t.writes))
	for _, k := range t.sortedKeys() {
		e := t.writes[k]
		if e.del {
			b.Delete([]byte(k))
		} else {
			b.Set([]byte(k), e.val)
		}
		keys = append(keys, []byte(k))
	}

	m := t.m
	m.mu.Lock()
	start := m.active[t]
	for _, rec := range m.log {
		if rec.seq <= start {
			continue
		}
		if key := t.conflicts(rec); key != nil {
			m.finish(t)
			m.mu.Unlock()
			return 0, &Conflict{Key: key}
		}
	}
	// With a Preparer, the order and the conflict record are settled under
	// the lock, and the wait for durability happens outside it, so
	// concurrent commits can share a sync.
	var seq uint64
	var err error
	commit := func() error { return nil }
	if p, ok := m.store.(storage.Preparer); ok {
		seq, commit, err = p.Prepare(&b)
	} else {
		seq, err = m.store.Apply(&b)
	}
	if err != nil {
		m.finish(t)
		m.mu.Unlock()
		return 0, err
	}
	m.log = append(m.log, commitRecord{seq: seq, keys: keys, ranges: t.ranges})
	m.gaps.written(t, keys)
	m.finish(t)
	hook := m.hook
	m.mu.Unlock()
	if ordered != nil {
		ordered()
	}
	if err := commit(); err != nil {
		return 0, err
	}
	if hook != nil {
		hook(seq, keys)
	}
	return seq, nil
}

// conflicts returns a key that rec wrote and t wrote or guarded, or nil. Its
// cost is linear in what rec wrote, plus a binary search per range, so
// big transactions committing side by side stay cheap.
func (t *Txn) conflicts(rec commitRecord) []byte {
	for _, k := range rec.keys {
		if _, ok := t.writes[string(k)]; ok {
			return k
		}
		if _, ok := t.points[string(k)]; ok {
			return k
		}
	}
	// rec.keys are sorted: find the first at or after each range's start.
	for _, s := range slices.Concat(t.guards, t.ranges) {
		i := searchKeys(rec.keys, s.lo)
		if i < len(rec.keys) && s.has(rec.keys[i]) {
			return rec.keys[i]
		}
		for _, r := range rec.ranges {
			if s.overlaps(r) {
				return nonNil(r.lo)
			}
		}
	}
	if len(rec.ranges) > 0 {
		writes := t.sortedKeys()
		points := slices.Sorted(maps.Keys(t.points))
		for _, r := range rec.ranges {
			for _, ks := range [][]string{writes, points} {
				i, _ := slices.BinarySearchFunc(ks, r.lo, func(k string, lo []byte) int { return bytes.Compare([]byte(k), lo) })
				if i < len(ks) && r.has([]byte(ks[i])) {
					return []byte(ks[i])
				}
			}
		}
	}
	return nil
}

// searchKeys returns the index of the first of the sorted keys at or
// after lo.
func searchKeys(keys [][]byte, lo []byte) int {
	i, _ := slices.BinarySearchFunc(keys, lo, bytes.Compare)
	return i
}

func (t *Txn) sortedKeys() []string {
	t.mergePending()
	if len(t.runs) == 0 {
		return nil
	}
	return t.runs[0]
}
