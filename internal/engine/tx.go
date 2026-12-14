package engine

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sandgorgon/polydb/internal/blob"
	"github.com/sandgorgon/polydb/internal/catalog"
	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/txn"
	"github.com/sandgorgon/polydb/value"
)

// Tx is a transaction on one database (spec/rhizome.md §9): it sees the
// database as it was when it began plus its own changes. Definition
// changes made in a transaction roll back with it. A Tx is not safe for
// concurrent use.
type Tx struct {
	db   *DB
	t    *txn.Txn
	base *catalog.Catalog
	edit *catalog.Edit
	user string
	now  time.Time

	guarded    bool // the catalog version key is guarded
	failed     error
	startBuild bool             // it defined an index to build in the background
	changed    map[value.ID]int // entities saved per kind, for statistics

	blobsPut map[[32]byte]bool // blobs stored or reused (blob.go)

	loadLimit     int64 // SetMaxMemory
	loadLimitSet  bool
	importing     bool       // ImportEntity: ref targets may come later
	alterJob      bool       // a background alter's own transaction
	startAlterJob bool       // this transaction starts a background alter
	blobSync      []blob.Loc // chunks to sync before committing
	commitSeq     *uint64    // set to the commit's sequence number
	purged        []Purge    // histories purged, for the log once committed

	cursors map[string]*txn.Cursor // getNear

	usesItems bool // it stored a collection item by item, or defined a rule or an index of elements: formatItems
}

// Catalog returns the catalog as this transaction sees it, including its
// own uncommitted definition changes.
func (tx *Tx) Catalog() *catalog.Catalog {
	if tx.edit != nil {
		return tx.edit.Catalog()
	}
	return tx.base
}

// ReadOnly reports whether the transaction is read-only.
func (tx *Tx) ReadOnly() bool { return tx.t.ReadOnly() }

// Commit commits the transaction. On a conflict it returns an error with
// CodeConflict; the transaction can then be retried from the start.
func (tx *Tx) Commit() error { return tx.CommitOrdered(nil) }

// CommitOrdered is Commit, and calls ordered (if not nil) exactly once:
// as soon as the commit's place among the others is settled, before it is
// durable, or when it fails.
func (tx *Tx) CommitOrdered(ordered func()) error {
	done := func() {
		if ordered != nil {
			ordered()
			ordered = nil
		}
	}
	defer done()
	if tx.failed != nil {
		tx.t.Rollback()
		return tx.failed
	}
	var newCat *catalog.Catalog
	if tx.edit != nil && tx.edit.Changed() {
		var err error
		if newCat, err = tx.edit.Commit(tx.t); err != nil {
			tx.t.Rollback()
			return wrap(CodeInternal, err)
		}
		tx.t.Set(keys.CatalogVersion, value.Encode(value.Int(newCat.Version())))
		tx.usesItems = tx.usesItems || needsItems(newCat)
	}
	if err := tx.syncBlobs(); err != nil {
		tx.t.Rollback()
		return err
	}
	if tx.usesItems {
		if err := tx.db.eng.useFormat(formatItems); err != nil {
			tx.t.Rollback()
			return err
		}
	}
	seq, err := tx.t.CommitOrdered(done)
	if err != nil {
		code := CodeInternal
		if err == txn.ErrReadOnly {
			code = CodeConstraint
		}
		return wrap(code, err)
	}
	if tx.commitSeq != nil {
		*tx.commitSeq = seq
	}
	if tx.startAlterJob {
		tx.startAlterJob = false
		tx.db.kickAlterer()
	}
	if newCat != nil {
		tx.db.setCatalog(newCat)
	}
	if tx.startBuild {
		tx.db.kickBuilder()
	}
	for kind, n := range tx.changed {
		tx.db.changes(kind).Add(int64(n))
	}
	tx.notePurges()
	return nil
}

// Rollback discards the transaction. It is safe to call after Commit.
func (tx *Tx) Rollback() {
	if tx.startAlterJob {
		tx.startAlterJob = false
		tx.db.alters.Add(-1)
	}
	tx.t.Rollback()
}

// writable checks the transaction may write, and guards the catalog
// version so a concurrent definition change makes one of the two fail.
func (tx *Tx) writable() error {
	if tx.t.ReadOnly() {
		return errorf(CodeConstraint, "the transaction is read-only")
	}
	if !tx.guarded {
		tx.t.GuardKey(keys.CatalogVersion)
		tx.guarded = true
	}
	return nil
}

// editing returns the transaction's catalog edit, starting one if needed.
func (tx *Tx) editing() (*catalog.Edit, error) {
	if err := tx.writable(); err != nil {
		return nil, err
	}
	if tx.edit == nil {
		tx.edit = tx.base.Edit(tx.db.eng.ids)
	}
	return tx.edit, nil
}

// fail records an error that leaves the transaction's buffered writes
// inconsistent; Commit will refuse.
func (tx *Tx) fail(err error) error {
	if tx.failed == nil {
		tx.failed = err
	}
	return err
}

func (tx *Tx) newID() value.ID { return tx.db.eng.ids.New() }

// Now returns the transaction's time: when it began, from the engine's
// clock. Every statement in the transaction sees the same time.
func (tx *Tx) Now() time.Time { return tx.timeNow().Go() }

func (tx *Tx) timeNow() value.Time {
	t, err := value.NewTime(tx.now)
	if err != nil {
		t, _ = value.NewTime(time.Unix(0, 0))
	}
	return t
}

// --- low-level reads ---

func (tx *Tx) get(k []byte) ([]byte, bool, error) {
	v, ok, err := tx.t.Get(k)
	if err != nil {
		return nil, false, wrap(CodeInternal, err)
	}
	return v, ok, nil
}

// maxCursors bounds the cursors a transaction keeps.
const maxCursors = 16

// getNear is get for keys often read in ascending order: entity headers
// (name "") and one field of entity after entity.
func (tx *Tx) getNear(name string, k []byte) ([]byte, bool, error) {
	c, ok := tx.cursors[name]
	if !ok {
		if len(tx.cursors) >= maxCursors {
			return tx.get(k)
		}
		if tx.cursors == nil {
			tx.cursors = map[string]*txn.Cursor{}
		}
		c = tx.t.Cursor()
		tx.cursors[name] = c
	}
	v, ok, err := c.Get(k)
	if err != nil {
		return nil, false, wrap(CodeInternal, err)
	}
	return v, ok, nil
}

// scan calls fn for each key with the given prefix. If guard is set, the
// range is guarded so the result stays valid until commit.
func (tx *Tx) scan(prefix []byte, guard bool, fn func(k, v []byte) error) error {
	opts := keys.Range(prefix)
	if guard {
		tx.t.Guard(opts.Lower, opts.Upper)
	}
	it := tx.t.Iter(opts)
	defer it.Close()
	for it.Next() {
		if err := fn(it.Key(), it.Value()); err != nil {
			return err
		}
	}
	return wrap(CodeInternal, it.Err())
}

// node returns what id names.
func (tx *Tx) node(id value.ID, guard bool) (keys.NodeRef, bool, error) {
	k := keys.Node(id)
	if guard {
		tx.t.GuardKey(k)
	}
	b, ok, err := tx.get(k)
	if err != nil || !ok {
		return keys.NodeRef{}, false, err
	}
	n, err := keys.DecodeNode(b)
	return n, true, wrap(CodeInternal, err)
}

// --- entity state ---

// entState is an entity being changed: loaded, modified in memory, then
// saved with save, which writes only what changed and keeps the side
// records (kind membership, node records, unique and back-ref keys) in
// step.
type entState struct {
	e        *model.Entity
	kind     *model.Kind // nil for kindless
	origKind *model.Kind
	fields   map[string]*model.Field
	orig     map[string]*model.Field // as loaded; nil for a new entity
	isNew    bool
	deleted  bool
	// blobs names the loaded fields whose records held blob references.
	blobs map[string]bool
	// items are the loaded collections stored item by item, and edited
	// those of them changed so (items.go).
	items, edited map[string]keys.Items
	// imported keeps the metadata an import gives (ImportEntity).
	imported bool
}

func (tx *Tx) loadEntity(id value.ID) (*entState, error) { return tx.loadEntityAs(id, loadWhole) }

// loadMode is how loadEntityAs gives values stored outside the field's
// record.
type loadMode int

const (
	loadWhole loadMode = iota // large values as value.Lazy, collections whole
	loadItems                 // collections stored item by item as keys.Items
	loadRefs                  // also large values as value.BlobRef: only for reading
)

func (tx *Tx) loadEntityAs(id value.ID, mode loadMode) (*entState, error) {
	b, ok, err := tx.get(keys.Entity(id))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errorf(CodeNotFound, "no entity %s", id)
	}
	e, err := keys.DecodeEntity(id, b)
	if err != nil {
		return nil, wrap(CodeInternal, err)
	}
	st := &entState{e: e, fields: map[string]*model.Field{}, orig: map[string]*model.Field{}}
	if !e.Kind.IsZero() {
		k, ok := tx.Catalog().KindByID(e.Kind)
		if !ok {
			return nil, errorf(CodeInternal, "entity %s has unknown kind %s", id, e.Kind)
		}
		st.kind, st.origKind = k, k
	}
	cat := tx.Catalog()
	err = tx.scan(keys.Fields(id), false, func(k, v []byte) error {
		_, name, err := keys.ParseField(k)
		if err != nil {
			return wrap(CodeInternal, err)
		}
		f, err := keys.DecodeField(id, name, v, cat)
		if err != nil {
			return wrap(CodeInternal, err)
		}
		if _, ok := f.Value.(value.BlobRef); ok {
			if mode == loadRefs {
				st.fields[name], st.orig[name] = f, f
				return nil
			}
			if f.Value, err = tx.lazy(f.Value); err != nil {
				return err
			}
			if st.blobs == nil {
				st.blobs = map[string]bool{}
			}
			st.blobs[name] = true
		}
		if it, ok := f.Value.(keys.Items); ok {
			if st.items == nil {
				st.items = map[string]keys.Items{}
			}
			st.items[name] = it
			if mode == loadWhole {
				if f.Value, err = tx.whole(it); err != nil {
					return err
				}
			}
		}
		st.fields[name], st.orig[name] = f, f
		return nil
	})
	return st, err
}

// fieldDef returns the definition of a field of st: from the kind for
// declared fields, from the field itself for added ones.
func fieldDef(kind *model.Kind, f *model.Field) *model.FieldDef {
	if f.Declared && kind != nil {
		if fd, ok := kind.Field(f.Name); ok {
			return fd
		}
	}
	return f.Def
}

// names returns the entity's field names plus the kind's declared names,
// for "did you mean" suggestions.
func (st *entState) names() []string {
	var out []string
	for n := range st.fields {
		out = append(out, n)
	}
	if st.kind != nil {
		for _, fd := range st.kind.Fields {
			out = append(out, fd.Name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// save writes the changes in st.
func (tx *Tx) save(st *entState) error {
	if err := tx.writable(); err != nil {
		return err
	}
	cat := tx.Catalog()
	id := st.e.ID
	if err := tx.checkNotAltering(st.kind); err != nil {
		return err
	}
	if st.origKind != st.kind {
		if err := tx.checkNotAltering(st.origKind); err != nil {
			return err
		}
	}
	if st.deleted {
		for name, f := range st.orig { // to remove its index entries
			if tx.elementsIndexed(st, name) {
				v, err := tx.whole(f.Value)
				if err != nil {
					return err
				}
				f.Value = v
			}
		}
	}
	if !st.deleted {
		if err := tx.emptyQueues(st); err != nil {
			return err
		}
		if err := checkRequired(st); err != nil {
			return err
		}
		if err := tx.readNeeded(st); err != nil {
			return err
		}
		if err := tx.checkEntity(st); err != nil {
			return err
		}
	}

	// What the changed fields' records hold: large values go to the blob
	// store first, and history versions hold the same references.
	stored := map[string]value.Value{}
	if !st.deleted {
		for name, f := range st.fields {
			if old, ok := st.orig[name]; (ok && old == f) || f.Value == nil {
				continue
			}
			v, err := tx.storeValue(id, f.Value)
			if err != nil {
				return err
			}
			stored[name] = v
		}
	}
	if err := tx.droppedBlobs(st); err != nil {
		return err
	}
	if err := tx.recordHistory(st, stored); err != nil {
		return err
	}
	if k := st.kind; k != nil || st.origKind != nil {
		if k == nil || st.deleted {
			k = st.origKind
		}
		if tx.changed == nil {
			tx.changed = map[value.ID]int{}
		}
		tx.changed[k.ID]++
	}

	// Side keys: compute before and after, then write the difference.
	var before, after map[string][]byte
	var err error
	if !st.isNew {
		if before, err = tx.sideKeys(st.origKind, st.e, st.orig); err != nil {
			return err
		}
	}
	if !st.deleted {
		if after, err = tx.sideKeys(st.kind, st.e, st.fields); err != nil {
			return err
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			tx.t.Delete([]byte(k))
		}
	}
	for k, v := range after {
		if old, ok := before[k]; ok && bytes.Equal(old, v) {
			continue
		}
		if k[0] == keys.PrefixUnique {
			tx.t.GuardKey([]byte(k))
			if cur, ok, err := tx.get([]byte(k)); err != nil {
				return err
			} else if ok && !bytes.Equal(cur, id[:]) {
				return errorf(CodeConstraint, "%s already has this value, in entity %s", uniqueOf(st.kind, k), value.ID(cur))
			}
		}
		tx.t.Set([]byte(k), v)
	}

	// Fields.
	for name, old := range st.orig {
		if f, ok := st.fields[name]; !ok || st.deleted {
			tx.t.Delete(keys.Field(id, name))
			tx.t.Delete(keys.Node(old.ID))
			if it, ok := st.items[name]; ok {
				tx.deleteItems(it)
			}
		} else if f.ID != old.ID {
			tx.t.Delete(keys.Node(old.ID))
		}
	}
	if !st.deleted {
		for name, f := range st.fields {
			if old, ok := st.orig[name]; ok && old == f {
				continue // unchanged
			}
			out := f
			if ref, ok := stored[name].(value.BlobRef); ok {
				cp := *f
				cp.Value = ref
				out = &cp
			}
			v, err := tx.storeItems(st, name, f.Value)
			if err != nil {
				return err
			}
			if it, ok := v.(keys.Items); ok {
				cp := *f
				cp.Value = it
				out = &cp
			}
			rec, err := keys.EncodeField(out, cat)
			if err != nil {
				return wrap(CodeInternal, err)
			}
			tx.t.Set(keys.Field(id, name), rec)
			if old, ok := st.orig[name]; !ok || old.ID != f.ID {
				tx.t.Set(keys.Node(f.ID), keys.EncodeNode(keys.NodeRef{Kind: model.NodeField, Entity: id, Name: name}))
			}
		}
	}

	// Header, membership and node record.
	if st.deleted {
		tx.t.Delete(keys.Entity(id))
		tx.t.Delete(keys.Node(id))
		if !st.e.Kind.IsZero() {
			tx.t.Delete(keys.Member(st.e.Kind, id))
		}
		return nil
	}
	if !st.imported {
		st.e.Meta.Version++
		st.e.Meta.Updated = tx.timeNow()
	}
	tx.t.Set(keys.Entity(id), keys.EncodeEntity(st.e))
	if st.isNew {
		tx.t.Set(keys.Node(id), keys.EncodeNode(keys.NodeRef{Kind: model.NodeEntity}))
		if !st.e.Kind.IsZero() {
			tx.t.Set(keys.Member(st.e.Kind, id), nil)
		}
	}
	return nil
}

// emptyQueues gives every absent declared queue field an empty queue, so
// queues never need a value on create (spec/types.md §8).
func (tx *Tx) emptyQueues(st *entState) error {
	if st.kind == nil {
		return nil
	}
	for i := range st.kind.Fields {
		fd := &st.kind.Fields[i]
		if !fd.Type.Code.IsQueue() {
			continue
		}
		f, ok := st.fields[fd.Name]
		if ok && f.Value != nil {
			continue
		}
		q, err := value.NewQueue(fd.Type)
		if err != nil {
			return wrap(CodeInternal, err)
		}
		nf := &model.Field{ID: tx.newID(), Entity: st.e.ID, Name: fd.Name, Declared: true}
		if ok {
			cp := *f
			nf = &cp
		}
		nf.Value = q
		st.fields[fd.Name] = nf
	}
	return nil
}

// checkRequired checks that every required declared field has a value.
func checkRequired(st *entState) error {
	if st.kind == nil {
		return nil
	}
	for _, fd := range st.kind.Fields {
		if fd.Type.Nullable() {
			continue
		}
		if f, ok := st.fields[fd.Name]; !ok || f.Value == nil {
			return errorf(CodeConstraint, "%s.%s is required", st.kind.Name, fd.Name)
		}
	}
	return nil
}

// valueKey appends v's key to dst; ok is false if v can't be a key. A
// large value's key holds its start and hash (value.KeyPrefixLen), and
// reading a lazy value's start can fail.
func valueKey(dst []byte, v value.Value) ([]byte, bool, error) {
	if !value.IsKeyable(v) {
		return dst, false, nil
	}
	k, err := value.AppendKey(dst, v)
	if err != nil {
		return dst, false, wrap(CodeInternal, err)
	}
	return k, true, nil
}

// sideKeys returns the unique and back-ref keys an entity's fields need,
// with their values.
func (tx *Tx) sideKeys(kind *model.Kind, e *model.Entity, fields map[string]*model.Field) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, f := range fields {
		fd := fieldDef(kind, f)
		if fd == nil || f.Value == nil {
			continue
		}
		if fd.OnDelete == model.RefRestrict {
			if r, ok := f.Value.(value.Ref); ok {
				out[string(keys.BackRef(r.Target, f.ID))] = nil
			}
		}
		if fd.Unique && f.Declared && kind != nil && !value.IsNull(f.Value) {
			k, ok, err := valueKey(nil, f.Value)
			if err != nil {
				return nil, err
			}
			if ok {
				out[string(keys.Unique(kind.ID, f.Name, k))] = e.ID[:]
			}
		}
	}
	if kind != nil {
		for _, ix := range tx.Catalog().IndexesOn(kind.ID) {
			k, ok, err := uniqueIndexKey(ix, fields)
			if err != nil {
				return nil, err
			}
			if ok {
				out[string(k)] = e.ID[:]
			}
			entries, err := tx.indexEntries(ix, e.ID, fields)
			if err != nil {
				return nil, err
			}
			for k, v := range entries {
				out[k] = v
			}
		}
	}
	return out, nil
}

// uniqueIndexKey returns the unique key of a unique index for the given
// fields, or false if the index isn't unique or a field is absent or null.
func uniqueIndexKey(ix *model.Index, fields map[string]*model.Field) ([]byte, bool, error) {
	if !ix.Unique {
		return nil, false, nil
	}
	var vals []byte
	for _, k := range ix.Keys {
		f, ok := fields[k.Field]
		if !ok || f.Value == nil || value.IsNull(f.Value) || len(k.Path) > 0 {
			return nil, false, nil
		}
		var err error
		if vals, ok, err = valueKey(vals, f.Value); !ok || err != nil {
			return nil, false, err
		}
	}
	return keys.Unique(ix.ID, "", vals), true, nil
}

// uniqueOf names what a unique key belongs to, for errors: a unique
// field (the key holds its name after the kind's ID) or a unique index.
func uniqueOf(k *model.Kind, key string) string {
	const owner = 1 + 16
	if len(key) > owner {
		if name, _, ok := strings.Cut(key[owner:], "\x00"); ok && name != "" {
			if k != nil {
				return fmt.Sprintf("unique field %s.%s", k.Name, name)
			}
			return "unique field " + name
		}
	}
	return "a unique index"
}
