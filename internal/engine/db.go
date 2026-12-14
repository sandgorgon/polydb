package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sandgorgon/polydb/internal/blob"
	"github.com/sandgorgon/polydb/internal/catalog"
	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/storage/lsm"
	"github.com/sandgorgon/polydb/internal/txn"
	"github.com/sandgorgon/polydb/value"
)

// DB is one database. It is safe for concurrent use.
type DB struct {
	name string
	dir  string // its directory's number, with an engine Dir
	eng  *Engine
	mgr  *txn.Manager
	cat  atomic.Pointer[catalog.Catalog]

	wmu     sync.Mutex
	waiters map[string]*waitList // PopWait waiters by field key

	turnMu sync.Mutex
	turns  map[string]*turn // statements in line for contended data, by key

	exprs sync.Map // exprKey → *lang.Compiled, for the current catalog

	build   *builder // background index builds
	buildMu sync.Mutex

	sweepQuit, sweepDone chan struct{} // the background history sweep
	statsQuit, statsDone chan struct{} // the background statistics refresh
	statChanges          sync.Map      // kind ID → *atomic.Int64: changes since its last sample
	sizes                sizes         // counts behind estimates

	alter          *alterer     // background alters (alter.go)
	alters         atomic.Int64 // alters running, or about to
	rewritingKinds sync.Map     // kind ID → *model.Kind: kinds whose entities an alter is rewriting

	blobs   *blob.Store // large values (blob.go)
	collect sync.Mutex  // one blob collection at a time (sweeper, compact database)
	touchMu sync.Mutex
	touched map[uint32]uint64 // blob segment → store seq of its last append
}

// Name returns the database's name.
func (db *DB) Name() string { return db.name }

// Catalog returns the current committed catalog.
func (db *DB) Catalog() *catalog.Catalog { return db.cat.Load() }

// TxOptions configure a transaction.
type TxOptions struct {
	ReadOnly bool
	// User is recorded as the owner of entities the transaction creates.
	User string
}

// Begin starts a transaction. It must end with Commit or Rollback.
func (db *DB) Begin(opts TxOptions) *Tx {
	tx := db.newTx(db.mgr.Begin(opts.ReadOnly), opts)
	// A commit that changes definitions becomes visible just before its
	// catalog is installed. A transaction that writes must not pair the
	// new data with the old catalog, so wait for it.
	if !opts.ReadOnly {
		v, _ := storedCatalog(tx.t.Get) // what uses tx fails as this did
		for range 1000 {
			if v <= tx.base.Version() {
				break
			}
			time.Sleep(10 * time.Microsecond)
			tx.base = db.cat.Load()
		}
	}
	return tx
}

func (db *DB) newTx(t *txn.Txn, opts TxOptions) *Tx {
	return &Tx{db: db, t: t, base: db.cat.Load(), user: opts.User, now: db.eng.opts.Now()}
}

// storedCatalog reads the version of the stored catalog with get; a
// database whose definitions never changed has none, which is 0.
func storedCatalog(get func([]byte) ([]byte, bool, error)) (uint64, error) {
	b, ok, err := get(keys.CatalogVersion)
	if err != nil || !ok {
		return 0, wrap(CodeInternal, err)
	}
	v, err := value.Decode(b)
	if err != nil {
		return 0, wrap(CodeInternal, err)
	}
	n, _ := v.(value.Int)
	return uint64(n), nil
}

// BeginLatest starts a read-write transaction that also sees commits
// still being made durable (txn.BeginLatest), for a statement that runs
// in a transaction of its own: nothing it returns, nor an error, may be
// passed on before Commit or Settle returns nil.
func (db *DB) BeginLatest(opts TxOptions) *Tx {
	tx := db.newTx(db.mgr.BeginLatest(), opts)
	if v, err := storedCatalog(tx.t.Get); err != nil || v != tx.base.Version() {
		// A definition change is being committed, and its catalog isn't
		// installed yet.
		tx.Rollback()
		return db.Begin(opts)
	}
	return tx
}

// Settle waits until everything tx could read is durable. It is for a
// transaction from BeginLatest that is rolled back instead of committed.
func (tx *Tx) Settle() error { return wrap(CodeInternal, tx.t.Settle()) }

// Update runs fn in a read-write transaction and commits it if fn returns
// nil. It doesn't retry on conflict; see Retry.
func (db *DB) Update(fn func(*Tx) error) error {
	return db.run(TxOptions{}, fn)
}

// View runs fn in a read-only transaction.
func (db *DB) View(fn func(*Tx) error) error {
	return db.run(TxOptions{ReadOnly: true}, fn)
}

func (db *DB) run(opts TxOptions, fn func(*Tx) error) error {
	tx := db.Begin(opts)
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Retry runs fn in read-write transactions until it commits without a
// conflict, at most attempts times.
func (db *DB) Retry(attempts int, fn func(*Tx) error) error {
	var err error
	for range max(attempts, 1) {
		if err = db.Update(fn); !IsConflict(err) {
			return err
		}
	}
	return err
}

// turn is the line for one contended key. The channel holds a token
// while nobody has the turn.
type turn struct {
	ch   chan struct{}
	refs int // holding or waiting
}

// Turn waits for the caller's turn to change the data that conflict, an
// error from Commit, was about, and returns the function that passes the
// turn on. Transactions that take turns don't conflict with each other
// over that data, where running them again side by side would have all
// but one of them fail every time. A turn promises nothing: others may
// still change the data without one. A caller holds at most one, so
// turns can't deadlock. It fails only if ctx ends first.
func (db *DB) Turn(ctx context.Context, conflict error) (func(), error) {
	var key string
	var c *txn.Conflict
	if errors.As(conflict, &c) {
		key = string(c.Key)
	}
	db.turnMu.Lock()
	t := db.turns[key]
	if t == nil {
		t = &turn{ch: make(chan struct{}, 1)}
		t.ch <- struct{}{}
		if db.turns == nil {
			db.turns = map[string]*turn{}
		}
		db.turns[key] = t
	}
	t.refs++
	db.turnMu.Unlock()
	leave := func() {
		db.turnMu.Lock()
		if t.refs--; t.refs == 0 {
			delete(db.turns, key)
		}
		db.turnMu.Unlock()
	}
	select {
	case <-t.ch:
		return func() { t.ch <- struct{}{}; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// setCatalog installs c if it is newer than the current catalog.
func (db *DB) setCatalog(c *catalog.Catalog) {
	for {
		cur := db.cat.Load()
		if c.Version() <= cur.Version() {
			return
		}
		if db.cat.CompareAndSwap(cur, c) {
			db.exprs.Clear()
			return
		}
	}
}

func (db *DB) close() error {
	db.stopStats()
	db.stopSweeper()
	db.stopBuilder()
	db.stopAlterer()
	db.wmu.Lock()
	for _, wl := range db.waiters {
		for _, w := range wl.list {
			w.closed = true
			w.signal()
		}
	}
	db.wmu.Unlock()
	err := db.mgr.Store().Close()
	if berr := db.blobs.Close(); err == nil {
		err = berr
	}
	return err
}

// StoreMetrics returns the on-disk store's shape and work since it
// opened; ok is false for a database kept in memory.
func (db *DB) StoreMetrics() (m lsm.Metrics, ok bool) {
	s, ok := db.mgr.Store().(*lsm.Store)
	if !ok {
		return m, false
	}
	return s.Metrics(), true
}
