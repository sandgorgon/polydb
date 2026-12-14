package engine

import (
	"context"
	"slices"

	"github.com/sandgorgon/polydb/internal/blob"
	"github.com/sandgorgon/polydb/internal/catalog"
	"time"

	"github.com/sandgorgon/polydb/internal/fulltext"
	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/value"
)

// Secondary indexes (spec/rhizome.md §5.4). Every save writes the entries
// of the indexes on the entity's kind, in the same transaction as the
// data, so an index never disagrees with it. Entities that existed before
// the index was defined are indexed by a background builder, which walks
// the kind in ID order a batch at a time and records how far it got
// (keys.IndexBuild). An index is ready, and the planner may use it, once
// that record is gone. Small kinds are indexed at once instead.

// syncBuildLimit is the most entities a kind may have for a new index to
// be built in the defining transaction.
const syncBuildLimit = 1000

// buildBatch is the most entities the builder indexes per transaction.
// A batch conflicts when a writer changes any of its entities, so after a
// conflict the builder halves its batch (to minBuildBatch), and doubles
// it again after each success: busy kinds still make progress.
const (
	buildBatch    = 256
	minBuildBatch = 8
)

// indexEntries returns an entity's entries in a non-unique index, with
// their values: for a value index one, or one per element when a key is a
// set or list, and none when a key is absent, null or empty, a path finds
// nothing, or a value can't be a key; for a text
// index one per word per field, holding the word's positions, and when
// it is scored one per field holding the text's length in words.
func (tx *Tx) indexEntries(ix *model.Index, id value.ID, fields map[string]*model.Field) (map[string][]byte, error) {
	if ix.Unique {
		return nil, nil
	}
	if ix.Text {
		out := map[string][]byte{}
		for i, k := range ix.Keys {
			f, ok := fields[k.Field]
			if !ok || f.Value == nil || f.Value.Code() != value.CodeText {
				continue
			}
			pos := map[string][]int{}
			words := 0
			tk := fulltext.NewTokenizer(func(tok fulltext.Token) {
				pos[tok.Word] = append(pos[tok.Word], tok.Pos)
				words++
			})
			if err := writeText(tk, f.Value); err != nil {
				return nil, err
			}
			tk.Close()
			for w, ps := range pos {
				out[string(keys.TextEntry(ix.ID, w, id, i))] = keys.EncodePositions(ps)
			}
			if ix.Scored {
				out[string(keys.TextLength(ix.ID, id, i))] = keys.EncodeLength(words)
			}
		}
		return out, nil
	}
	// Each combination of the keys' values is an entry. Only one key can
	// have several.
	vals := [][]byte{nil}
	for _, k := range ix.Keys {
		v, ok := tx.columnValue(k, fields)
		if !ok || value.IsNull(v) {
			return nil, nil
		}
		vs := []value.Value{v}
		switch c := v.(type) {
		case value.Set:
			vs = c.Values()
		case value.List:
			vs = c.Values()
		case keys.Items:
			return nil, errorf(CodeInternal, "index %s: %s isn't loaded", ix.Name, k.Field)
		}
		var next [][]byte
		for _, v := range vs {
			for _, prefix := range vals {
				key, ok, err := valueKey(slices.Clip(prefix), v)
				if err != nil {
					return nil, err
				}
				if ok && !value.IsNull(v) {
					next = append(next, key)
				}
			}
		}
		vals = next
	}
	out := make(map[string][]byte, len(vals))
	for _, v := range vals {
		out[string(keys.IndexEntry(ix.ID, v, id))] = nil
	}
	return out, nil
}

// needsItems reports whether cat has definitions that versions before
// formatItems can't keep to: rules, or an index of the elements of a set
// or list, which they would write wrong.
func needsItems(cat *catalog.Catalog) bool {
	if len(cat.Rules()) > 0 {
		return true
	}
	for _, k := range cat.Kinds() {
		for _, ix := range cat.IndexesOn(k.ID) {
			if slices.ContainsFunc(ix.Keys, func(key model.IndexKey) bool { return !ix.Text && k.Elements(key) != nil }) {
				return true
			}
		}
	}
	return false
}

// elementsIndexed reports whether an index holds the elements of st's
// field name, so that saving needs the whole collection.
func (tx *Tx) elementsIndexed(st *entState, name string) bool {
	for _, k := range []*model.Kind{st.kind, st.origKind} {
		if k == nil || k.Elements(model.IndexKey{Field: name}) == nil {
			continue
		}
		for _, ix := range tx.Catalog().IndexesOn(k.ID) {
			if slices.ContainsFunc(ix.Keys, func(key model.IndexKey) bool { return key.Field == name }) {
				return true
			}
		}
	}
	return false
}

// writeText writes a text value to tk, a lazy one a piece at a time.
func writeText(tk *fulltext.Tokenizer, v value.Value) error {
	switch t := v.(type) {
	case value.Text:
		tk.WriteString(t.Go())
	case value.Lazy:
		buf := make([]byte, blob.ChunkSize)
		for off := int64(0); off < t.Len(); {
			p := buf[:min(int64(len(buf)), t.Len()-off)]
			if _, err := t.Src.ReadAt(p, off); err != nil {
				return wrap(CodeInternal, err)
			}
			tk.Write(p)
			off += int64(len(p))
		}
	}
	return nil
}

// buildIndex indexes a new non-unique index's existing entities: at once
// for a small kind, otherwise in the background after commit.
func (tx *Tx) buildIndex(ix *model.Index) error {
	var ids []value.ID
	stop := errorf(CodeInternal, "stop")
	err := tx.scan(keys.Members(ix.Kind), false, func(k, _ []byte) error {
		if len(ids) > syncBuildLimit {
			return stop
		}
		ids = append(ids, value.ID(k[len(k)-16:]))
		return nil
	})
	if err != nil && err != stop {
		return err
	}
	if len(ids) > syncBuildLimit {
		tx.t.Set(keys.IndexBuild(ix.ID), keys.EncodeBuildState(keys.BuildState{}))
		tx.startBuild = true
		return nil
	}
	for _, id := range ids {
		if err := tx.indexEntity(ix, id); err != nil {
			return err
		}
	}
	return nil
}

// indexEntity writes one entity's entry in an index.
func (tx *Tx) indexEntity(ix *model.Index, id value.ID) error {
	load := tx.loadForUpdate
	if k, ok := tx.Catalog().KindByID(ix.Kind); ok && slices.ContainsFunc(ix.Keys, func(key model.IndexKey) bool { return k.Elements(key) != nil }) {
		load = tx.loadEntity // whole: it indexes a collection's elements
	}
	st, err := load(id)
	if err != nil {
		return err
	}
	entries, err := tx.indexEntries(ix, id, st.fields)
	if err != nil {
		return err
	}
	for k, v := range entries {
		tx.t.Set([]byte(k), v)
	}
	return nil
}

// IndexState is how far an index is built.
type IndexState struct {
	Ready bool  // complete and usable
	Done  int64 // while building: entities indexed so far
}

// IndexState reports whether an index is ready, as this transaction sees
// it.
func (tx *Tx) IndexState(ix *model.Index) (IndexState, error) {
	if _, ok := tx.db.rewriting(ix.Kind); ok {
		return IndexState{}, nil // an alter is rewriting the kind
	}
	if ix.Unique {
		return IndexState{Ready: true}, nil
	}
	b, ok, err := tx.get(keys.IndexBuild(ix.ID))
	if err != nil || !ok {
		return IndexState{Ready: err == nil}, err
	}
	s, err := keys.DecodeBuildState(b)
	if err != nil {
		return IndexState{}, wrap(CodeInternal, err)
	}
	return IndexState{Done: s.Done}, nil
}

// builder runs a database's background index builds.
type builder struct {
	kick chan struct{}
	quit chan struct{}
	done chan struct{}
	err  error // the last error that stopped a build, other than a conflict
}

func (db *DB) startBuilder() {
	db.build = &builder{kick: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	go db.buildLoop()
	db.kickBuilder() // resume builds a restart interrupted
}

func (db *DB) kickBuilder() {
	select {
	case db.build.kick <- struct{}{}:
	default:
	}
}

func (db *DB) stopBuilder() {
	close(db.build.quit)
	<-db.build.done
}

func (db *DB) buildLoop() {
	defer close(db.build.done)
	for {
		select {
		case <-db.build.quit:
			return
		case <-db.build.kick:
		}
		batch := buildBatch
		for {
			select {
			case <-db.build.quit:
				return
			default:
			}
			more, err := db.buildStep(batch)
			if IsConflict(err) {
				batch = max(batch/2, minBuildBatch) // a writer changed an entity in the batch: redo it, smaller
				continue
			}
			batch = min(batch*2, buildBatch)
			if err != nil {
				db.buildMu.Lock()
				db.build.err = err
				db.buildMu.Unlock()
				break
			}
			if !more {
				break
			}
		}
	}
}

// buildStep indexes one batch of one index still being built, and
// reports whether there may be more to do.
func (db *DB) buildStep(batch int) (more bool, err error) {
	tx := db.Begin(TxOptions{})
	defer tx.Rollback()
	var ixID value.ID
	found := false
	stop := errorf(CodeInternal, "stop")
	err = tx.scan(keys.IndexBuilds(), false, func(k, _ []byte) error {
		ixID, found = value.ID(k[len(k)-16:]), true
		return stop
	})
	if err != nil && err != stop {
		return false, err
	}
	if !found {
		return false, nil
	}
	if err := tx.writable(); err != nil {
		return false, err
	}
	ix, ok := tx.Catalog().IndexByID(ixID)
	if !ok { // dropped
		tx.t.Delete(keys.IndexBuild(ixID))
		return true, tx.Commit()
	}
	b, _, err := tx.get(keys.IndexBuild(ixID))
	if err != nil {
		return false, err
	}
	state, err := keys.DecodeBuildState(b)
	if err != nil {
		return false, wrap(CodeInternal, err)
	}
	opts := keys.Range(keys.Members(ix.Kind))
	if !state.After.IsZero() {
		opts.Lower = append(keys.Member(ix.Kind, state.After), 0)
	}
	it := tx.t.Iter(opts)
	var ids []value.ID
	for len(ids) < batch && it.Next() {
		ids = append(ids, value.ID(it.Key()[len(it.Key())-16:]))
	}
	err = it.Err()
	it.Close()
	if err != nil {
		return false, wrap(CodeInternal, err)
	}
	for _, id := range ids {
		// Every save writes the entity's header: if a writer changes the
		// entity before this commits, the batch conflicts and is redone.
		tx.t.GuardKey(keys.Entity(id))
		if err := tx.indexEntity(ix, id); err != nil {
			return false, err
		}
	}
	if len(ids) < batch {
		tx.t.Delete(keys.IndexBuild(ixID))
	} else {
		state.After, state.Done = ids[len(ids)-1], state.Done+int64(len(ids))
		tx.t.Set(keys.IndexBuild(ixID), keys.EncodeBuildState(state))
	}
	return true, tx.Commit()
}

// BuildError returns the error that stopped a background index build, if
// any. Builds start again with the next index definition or restart.
func (db *DB) BuildError() error {
	db.buildMu.Lock()
	defer db.buildMu.Unlock()
	return db.build.err
}

// WaitIndexes waits until every index is built.
func (db *DB) WaitIndexes(ctx context.Context) error {
	for {
		pending := false
		err := db.View(func(tx *Tx) error {
			return tx.scan(keys.IndexBuilds(), false, func(_, _ []byte) error {
				pending = true
				return errorf(CodeInternal, "stop")
			})
		})
		if !pending {
			return nil
		}
		if err != nil && !pending {
			return err
		}
		if err := db.BuildError(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// ScanIndex calls fn with each entry of a non-unique index whose key
// encoding is in [lower, upper) (nil: unbounded), in key order, until fn
// returns false. vals is the entry's key encoding.
func (tx *Tx) ScanIndex(ix *model.Index, lower, upper []byte, fn func(id value.ID, vals []byte) bool) error {
	prefix := keys.IndexPrefix(ix.ID)
	opts := keys.Range(prefix)
	if lower != nil {
		opts.Lower = append(append([]byte(nil), prefix...), lower...)
	}
	if upper != nil {
		opts.Upper = append(append([]byte(nil), prefix...), upper...)
	}
	it := tx.t.Iter(opts)
	defer it.Close()
	for it.Next() {
		vals, id, err := keys.ParseIndexEntry(it.Key())
		if err != nil {
			return wrap(CodeInternal, err)
		}
		if !fn(id, vals) {
			return nil
		}
	}
	return wrap(CodeInternal, it.Err())
}

// VerifyIndexes checks every ready non-unique index against the data:
// each entity has exactly the entry its values call for, and no index
// that no longer exists has entries left. It reads the whole database.
func (db *DB) VerifyIndexes() error {
	return db.View(func(tx *Tx) error {
		cat := tx.Catalog()
		have := map[value.ID]map[string]string{}
		err := tx.scan(keys.Prefix(keys.PrefixIndex), false, func(k, v []byte) error {
			ixID := value.ID(k[1:17])
			if have[ixID] == nil {
				have[ixID] = map[string]string{}
			}
			have[ixID][string(k)] = string(v)
			return nil
		})
		if err != nil {
			return err
		}
		for ixID := range have {
			if _, ok := cat.IndexByID(ixID); !ok {
				return errorf(CodeInternal, "entries left for dropped index %s", ixID)
			}
		}
		for _, ix := range cat.Indexes() {
			if ix.Unique {
				continue
			}
			st, err := tx.IndexState(ix)
			if err != nil {
				return err
			}
			if !st.Ready {
				continue
			}
			want := map[string]string{}
			err = tx.scan(keys.Members(ix.Kind), false, func(k, _ []byte) error {
				id := value.ID(k[len(k)-16:])
				e, err := tx.loadEntity(id)
				if err != nil {
					return err
				}
				entries, err := tx.indexEntries(ix, id, e.fields)
				if err != nil {
					return err
				}
				for key, v := range entries {
					want[key] = string(v)
				}
				return nil
			})
			if err != nil {
				return err
			}
			for k, v := range want {
				if got, ok := have[ix.ID][k]; !ok || got != v {
					return errorf(CodeInternal, "index %s: entry %x is missing or wrong", ix.Name, k)
				}
			}
			for k := range have[ix.ID] {
				if _, ok := want[k]; !ok {
					return errorf(CodeInternal, "index %s: stale entry %x", ix.Name, k)
				}
			}
		}
		return nil
	})
}

// RebuildIndex builds an index again from the data: its entries are
// deleted and written anew, at once for a small kind, otherwise in the
// background (the planner doesn't use it meanwhile). A unique index
// checks for duplicates as it rebuilds.
func (tx *Tx) RebuildIndex(name string) error {
	if err := tx.writable(); err != nil {
		return err
	}
	ix, ok := tx.Catalog().Index(name)
	if !ok {
		return errorf(CodeNotFound, "no index %s", name)
	}
	if k, ok := tx.Catalog().KindByID(ix.Kind); ok {
		if err := tx.kindIdle(k); err != nil {
			return err
		}
	}
	if ix.Unique {
		p := keys.UniquePrefix(ix.ID, "")
		tx.t.DeleteRange(p, keys.Range(p).Upper)
		return tx.fail2(tx.buildUnique(ix))
	}
	if ix.Text && !ix.Scored { // built by 1.0: store lengths from now on
		e, err := tx.editing()
		if err != nil {
			return err
		}
		if err := e.ScoreIndex(name); err != nil {
			return wrap(CodeInternal, err)
		}
		ix, _ = tx.Catalog().Index(name)
	}
	p := keys.IndexPrefix(ix.ID)
	tx.t.DeleteRange(p, keys.Range(p).Upper)
	tx.t.Delete(keys.IndexBuild(ix.ID))
	return tx.fail2(tx.buildIndex(ix))
}
