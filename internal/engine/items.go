package engine

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/value"
)

// Large queues, sets and maps are stored item by item (spec/types.md
// §13.2), each item under its own key (keys.Items), so that changing one
// doesn't rewrite the rest. The field's record holds the collection's
// type and size, and every change to an item also writes it, so two
// transactions changing one collection conflict as they do for a small
// one.
//
// Nothing above the engine sees this: reads build the whole value. Two
// paths go further. Push, Pop and EditItems change items without reading
// the others, and FieldItems reads the size or single items. An entity
// loaded to be changed (loadForUpdate) holds keys.Items in place of such
// values; save reads one whole only when it must (needWhole).
//
// Lists and arrays stay whole: they are often vectors, read all at once,
// and removing an item moves the positions of those after it.

const (
	// DefaultItemThreshold is how many items a collection may have before
	// it is stored item by item.
	DefaultItemThreshold = 1000
	// itemThresholdBytes is how large its encoding may be before it is.
	itemThresholdBytes = 64 << 10
)

// A collection goes back to one record when it shrinks to half of the
// thresholds, so that one around them doesn't go back and forth.
func (tx *Tx) itemThresholds(stored bool) (count int, size int64) {
	count, size = tx.db.eng.opts.ItemThreshold, itemThresholdBytes
	if stored {
		return count / 2, size / 2
	}
	return count, size
}

func (tx *Tx) itemsShrunk(it keys.Items) bool {
	n, size := tx.itemThresholds(true)
	return it.Count <= n && it.Bytes <= size
}

// byItem reports whether v should be stored item by item; stored says
// whether the field's collection is now.
func (tx *Tx) byItem(v value.Value, stored bool) bool {
	var n int
	switch x := v.(type) {
	case value.Queue:
		n = x.Len()
	case value.Set:
		n = x.Len()
	case value.Map:
		n = x.Len()
	default:
		return false
	}
	count, size := tx.itemThresholds(stored)
	return n > count || n > 0 && int64(len(value.Encode(v))) > size
}

// whole returns v with a collection stored item by item read whole.
func (tx *Tx) whole(v value.Value) (value.Value, error) {
	it, ok := v.(keys.Items)
	if !ok {
		return v, nil
	}
	items := make([]value.Value, 0, it.Count)
	var vals []value.Value // a map's
	var prios []int64
	if it.Of == value.CodePriority {
		prios = make([]int64, 0, it.Count)
	}
	err := tx.scanItems(it, func(k, b []byte) (bool, error) {
		switch it.Of {
		case value.CodeMap:
			mk, mv, err := decodeEntry(b)
			if err != nil {
				return false, err
			}
			items, vals = append(items, mk), append(vals, mv)
			return true, nil
		case value.CodePriority:
			p, err := it.Priority(k)
			if err != nil {
				return false, err
			}
			prios = append(prios, p)
		}
		x, err := value.Decode(b)
		items = append(items, x)
		return true, err
	})
	if err != nil {
		return nil, err
	}
	if len(items) != it.Count {
		return nil, errorf(CodeInternal, "a %s should have %d items, but has %d", it.Of, it.Count, len(items))
	}
	var out value.Value
	switch it.Of {
	case value.CodeSet:
		out, err = value.NewSet(items...)
	case value.CodeMap:
		out, err = value.NewMap(items, vals)
	default:
		out, err = value.NewQueueOf(it.QueueType(), items, prios)
	}
	if err != nil {
		return nil, wrap(CodeInternal, err)
	}
	return out, nil
}

// scanItems calls fn with each item's key and record, in order, until it
// returns false. fn must not write.
func (tx *Tx) scanItems(it keys.Items, fn func(itemKey, b []byte) (bool, error)) error {
	opts := keys.Range(keys.ItemPrefix(it.ID))
	switch it.Of {
	case value.CodeFifo, value.CodeLifo, value.CodeRing:
		// Start past the items popped before: the store keeps their
		// deletions for a while.
		opts.Lower = keys.Item(it.ID, keys.SeqKey(it.Lo))
	case value.CodePriority:
		opts.Lower = keys.Item(it.ID, []byte(it.Head))
	}
	i := tx.t.Iter(opts)
	defer i.Close()
	for i.Next() {
		if more, err := fn(keys.ItemKey(i.Key()), i.Value()); err != nil {
			return wrap(CodeInternal, err)
		} else if !more {
			return nil
		}
	}
	return wrap(CodeInternal, i.Err())
}

func encodeEntry(k, v value.Value) []byte { return value.AppendValue(value.Encode(k), v) }

func decodeEntry(b []byte) (k, v value.Value, err error) {
	k, n, err := value.DecodeValue(b)
	if err != nil {
		return nil, nil, err
	}
	v, err = value.Decode(b[n:])
	return k, v, err
}

func (tx *Tx) deleteItems(it keys.Items) {
	p := keys.ItemPrefix(it.ID)
	tx.t.DeleteRange(p, storage.PrefixEnd(p))
}

// --- loading and saving entities ---

// loadForUpdate loads an entity to change it, leaving collections stored
// item by item as keys.Items.
func (tx *Tx) loadForUpdate(id value.ID) (*entState, error) { return tx.loadEntityAs(id, loadItems) }

// needWhole reports whether saving a change to the entity needs the
// whole value of field name: a check reads it.
func needWhole(st *entState, name string) bool {
	if st.kind != nil {
		for i := range st.kind.Fields {
			if mentions(st.kind.Fields[i].Check, name) {
				return true
			}
		}
	}
	for _, f := range st.fields {
		if !f.Declared && f.Def != nil && mentions(f.Def.Check, name) {
			return true
		}
	}
	return false
}

// keepsHistory reports whether changes to the field are recorded, as
// whole values.
func keepsHistory(st *entState, f *model.Field) bool {
	return historyOf(st.kind, fieldDef(st.kind, f)).On
}

// mentions reports whether an expression may read a field.
func mentions(src, name string) bool {
	for i := range len(src) {
		if src[i] >= utf8.RuneSelf {
			return true // it might spell the name in another form
		}
	}
	return strings.Contains(src, name)
}

// readNeeded reads whole the collections that saving st needs whole.
func (tx *Tx) readNeeded(st *entState) error {
	for name, f := range st.fields {
		if _, ok := f.Value.(keys.Items); !ok {
			continue
		}
		if needWhole(st, name) || st.orig[name] != f && keepsHistory(st, f) || tx.elementsIndexed(st, name) {
			v, err := tx.whole(f.Value)
			if err != nil {
				return err
			}
			f.Value = v // in place: st.orig may have the same field
		}
	}
	for name, old := range st.orig {
		// History compares the value before a change with the new one, and
		// an index its entries.
		f, ok := st.fields[name]
		if ok && f != old && keepsHistory(st, f) || f != old && tx.elementsIndexed(st, name) {
			v, err := tx.whole(old.Value)
			if err != nil {
				return err
			}
			old.Value = v
		}
	}
	return nil
}

// storeItems returns what the record of a changed field holds: its value,
// or keys.Items after writing the items that changed.
func (tx *Tx) storeItems(st *entState, name string, v value.Value) (value.Value, error) {
	if it, ok := v.(keys.Items); ok { // changed item by item
		return it, nil
	}
	if it, ok := st.edited[name]; ok { // the same, and v is the whole value
		return it, nil
	}
	old, had := st.items[name]
	if !tx.byItem(v, had) {
		if had {
			tx.deleteItems(old)
		}
		return v, nil
	}
	if had && old.Of == v.Code() {
		if v.Code().IsQueue() {
			// The same queue again, as when an alter rewrites the entity.
			q := v.(value.Queue)
			if o, ok := st.orig[name].Value.(value.Queue); ok && q.Limit() == old.Limit && q.LowFirst() == old.LowFirst && sameValue(o, q) {
				return old, nil
			}
		} else {
			return tx.mergeItems(old, v)
		}
	}
	if had {
		tx.deleteItems(old)
	}
	ed := tx.newItems(v.Code())
	switch x := v.(type) {
	case value.Queue:
		ed.it.Limit, ed.it.LowFirst = x.Limit(), x.LowFirst()
		prios := x.Priorities()
		for i, e := range x.Items() {
			k := keys.SeqKey(ed.it.Hi) // in pop order, for a lifo too
			if prios != nil {
				k = ed.it.PriorityKey(prios[i], ed.it.Hi)
			}
			ed.it.Hi++
			ed.add(k, value.Encode(e))
		}
	default:
		err := eachItem(v, func(k, b []byte) { ed.add(k, b) })
		if err != nil {
			return nil, err
		}
	}
	return ed.it, nil
}

// eachItem calls fn with the item key and record of each item of a set
// or map.
func eachItem(v value.Value, fn func(k, b []byte)) error {
	switch x := v.(type) {
	case value.Set:
		for e := range x.All() {
			k, err := value.Key(e)
			if err != nil {
				return wrap(CodeInternal, err)
			}
			fn(k, value.Encode(e))
		}
	case value.Map:
		for mk, mv := range x.All() {
			k, err := value.Key(mk)
			if err != nil {
				return wrap(CodeInternal, err)
			}
			fn(k, encodeEntry(mk, mv))
		}
	}
	return nil
}

// mergeItems makes a stored set or map equal v, writing only the items
// that differ.
func (tx *Tx) mergeItems(old keys.Items, v value.Value) (value.Value, error) {
	want := map[string][]byte{}
	if err := eachItem(v, func(k, b []byte) { want[string(k)] = b }); err != nil {
		return nil, err
	}
	type change struct {
		k   string
		was []byte
	}
	var gone, changed []change
	err := tx.scanItems(old, func(k, b []byte) (bool, error) {
		w, ok := want[string(k)]
		switch {
		case !ok:
			gone = append(gone, change{string(k), b})
		case !bytes.Equal(w, b):
			changed = append(changed, change{string(k), b})
		default:
			delete(want, string(k))
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	ed := &ItemEdit{tx: tx, it: old}
	for _, c := range gone {
		ed.remove([]byte(c.k), c.was)
	}
	for _, c := range changed {
		ed.replace([]byte(c.k), c.was, want[c.k])
		delete(want, c.k)
	}
	for k, b := range want {
		ed.add([]byte(k), b)
	}
	return ed.it, nil
}

// --- changing items ---

// ItemEdit changes a collection stored item by item.
type ItemEdit struct {
	tx   *Tx
	it   keys.Items
	typ  *value.Type // the field's type, nil for a field of any type
	name string
}

func (tx *Tx) newItems(of value.Code) *ItemEdit {
	return &ItemEdit{tx: tx, it: keys.NewItems(of, tx.newID())}
}

func (e *ItemEdit) add(k, b []byte) {
	e.tx.usesItems = true
	e.tx.t.Set(keys.Item(e.it.ID, k), b)
	e.it.Count++
	e.it.Bytes += int64(len(b))
}

func (e *ItemEdit) remove(k, was []byte) {
	e.tx.t.Delete(keys.Item(e.it.ID, k))
	e.it.Count--
	e.it.Bytes -= int64(len(was))
}

func (e *ItemEdit) replace(k, was, b []byte) {
	e.tx.t.Set(keys.Item(e.it.ID, k), b)
	e.it.Bytes += int64(len(b)) - int64(len(was))
}

// push adds an item to a queue that has room for it.
func (e *ItemEdit) push(v value.Value, priority int64) error {
	b := value.Encode(v)
	switch e.it.Of {
	case value.CodeRing:
		if e.it.Count >= e.it.Limit {
			if _, err := e.pop(1); err != nil {
				return err
			}
		}
		fallthrough
	case value.CodeFifo:
		e.add(keys.SeqKey(e.it.Hi), b)
		e.it.Hi++
	case value.CodeLifo:
		e.it.Lo--
		e.add(keys.SeqKey(e.it.Lo), b)
	case value.CodePriority:
		k := e.it.PriorityKey(priority, e.it.Hi)
		e.it.Hi++
		e.add(k, b)
		if string(k) < e.it.Head {
			e.it.Head = string(k)
		}
	}
	return nil
}

// pop removes up to n items from a queue and returns them.
func (e *ItemEdit) pop(n int) ([]value.Value, error) {
	type item struct{ k, b []byte }
	n = min(n, e.it.Count)
	found := make([]item, 0, n)
	if e.it.Of == value.CodePriority {
		if n > 0 {
			err := e.tx.scanItems(e.it, func(k, b []byte) (bool, error) {
				found = append(found, item{bytes.Clone(k), b})
				return len(found) < n, nil
			})
			if err != nil {
				return nil, err
			}
		}
	} else {
		// One after another: no need to look for them.
		for i := range n {
			k := keys.SeqKey(e.it.Lo + uint64(i))
			b, ok, err := e.tx.get(keys.Item(e.it.ID, k))
			if err != nil {
				return nil, err
			}
			if !ok {
				break
			}
			found = append(found, item{k, b})
		}
	}
	if len(found) != n {
		return nil, errorf(CodeInternal, "a %s should have %d items, but ends after %d", e.it.Of, e.it.Count, len(found))
	}
	out := make([]value.Value, 0, n)
	for _, f := range found {
		v, err := value.Decode(f.b)
		if err != nil {
			return nil, wrap(CodeInternal, err)
		}
		out = append(out, v)
	}
	for _, f := range found {
		e.remove(f.k, f.b)
		if e.it.Of == value.CodePriority {
			e.it.Head = string(f.k) + "\x00" // after it
		} else {
			e.it.Lo++
		}
	}
	return out, nil
}

// editItems changes field f of st, which holds keys.Items, with fn, and
// leaves st to be saved.
func (tx *Tx) editItems(st *entState, f *model.Field, typ *value.Type, fn func(*ItemEdit) error) error {
	it := f.Value.(keys.Items)
	whole := needWhole(st, f.Name) || keepsHistory(st, f) || tx.elementsIndexed(st, f.Name)
	if whole {
		// The value before the change, while the items still make it.
		v, err := tx.whole(it)
		if err != nil {
			return err
		}
		f.Value = v
	}
	ed := &ItemEdit{tx: tx, it: it, typ: typ, name: f.Name}
	if err := fn(ed); err != nil {
		return err
	}
	var v value.Value = ed.it
	shrunk := tx.itemsShrunk(ed.it)
	if whole || shrunk {
		var err error
		if v, err = tx.whole(ed.it); err != nil {
			return tx.fail(err)
		}
	}
	if !shrunk { // else save stores it whole and deletes the items
		if st.edited == nil {
			st.edited = map[string]keys.Items{}
		}
		st.edited[f.Name] = ed.it
	}
	st.items[f.Name] = ed.it
	st.putValue(f, v)
	return nil
}

// errNotByItem stops an EditItems whose change needs the whole value.
var errNotByItem = errors.New("engine: the change needs the whole collection")

// EditItems changes a set or map stored item by item with fn, without
// reading all of it. It returns false, having changed nothing, when the
// field isn't stored so or its change can't be made so: then the caller
// sets the field's new value as a whole. fn must make every check that
// can fail before its first change.
func (tx *Tx) EditItems(id value.ID, field string, fn func(*ItemEdit) error) (bool, error) {
	st, err := tx.loadForUpdate(id)
	if err != nil {
		return false, err
	}
	f, ok := st.fields[field]
	if !ok {
		return false, nil
	}
	it, ok := f.Value.(keys.Items)
	if !ok || it.Of.IsQueue() {
		return false, nil
	}
	fd := fieldDef(st.kind, f)
	if fd == nil {
		return false, nil
	}
	typ := value.Required(fd.Type)
	switch typ.Code {
	case value.CodeAny:
		typ = nil
	case it.Of:
		// Setting the whole value checks the target of every ref<Kind>.
		refs := false
		typ.Names(func(c value.Code, _ string) { refs = refs || c == value.CodeRef })
		if refs {
			return false, nil
		}
	default:
		return false, nil // a union, say
	}
	if err := tx.writable(); err != nil {
		return false, err
	}
	if err := tx.editItems(st, f, typ, fn); err == errNotByItem {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, tx.fail2(tx.save(st))
}

// Get returns a map's value for key k, or false.
func (e *ItemEdit) Get(k value.Value) (value.Value, bool, error) {
	return (&Items{tx: e.tx, it: e.it}).Get(k)
}

// Put sets values in a map, or adds elements to a set (vals nil).
func (e *ItemEdit) Put(ks, vals []value.Value) error {
	type put struct{ k, b, was []byte }
	puts := make([]put, 0, len(ks))
	for i, k := range ks {
		elemType := e.typ
		if e.typ != nil {
			elemType = e.typ.Elem
			if e.it.Of == value.CodeMap {
				elemType = e.typ.Key
			}
		}
		c, err := e.conform(elemType, k)
		if err != nil {
			return err
		}
		if !value.Equal(c, k) {
			return errNotByItem // it might become equal to another
		}
		var one value.Value
		var v value.Value
		if e.it.Of == value.CodeMap {
			var valType *value.Type
			if e.typ != nil {
				valType = e.typ.Elem
			}
			if v, err = e.conform(valType, vals[i]); err != nil {
				return err
			}
			one, err = value.NewMap([]value.Value{c}, []value.Value{v})
		} else {
			one, err = value.NewSet(c)
		}
		if err != nil {
			return wrap(CodeType, err)
		}
		var p put
		if err := eachItem(one, func(k, b []byte) { p.k, p.b = k, b }); err != nil {
			return err
		}
		if p.was, _, err = e.tx.get(keys.Item(e.it.ID, p.k)); err != nil {
			return err
		}
		if p.was != nil && e.it.Of == value.CodeSet {
			// Of equal numbers of two types, a set keeps the one whose
			// type comes first (value.NewSet).
			old, err := value.Decode(p.was)
			if err != nil {
				return wrap(CodeInternal, err)
			}
			if old.Code() <= c.Code() {
				continue
			}
		}
		puts = append(puts, p)
	}
	for _, p := range puts {
		if p.was != nil {
			e.replace(p.k, p.was, p.b)
		} else {
			e.add(p.k, p.b)
		}
	}
	return nil
}

// Remove removes elements from a set, or the entries with the given keys
// from a map. Those it doesn't have are ignored.
func (e *ItemEdit) Remove(ks []value.Value) error {
	removed := map[string][]byte{}
	for _, k := range ks {
		if !value.IsKeyable(k) {
			continue
		}
		ik, err := value.Key(k)
		if err != nil {
			return wrap(CodeInternal, err)
		}
		was, ok, err := e.tx.get(keys.Item(e.it.ID, ik))
		if err != nil {
			return err
		}
		if ok {
			removed[string(ik)] = was
		}
	}
	for k, was := range removed {
		e.remove([]byte(k), was)
	}
	return nil
}

func (e *ItemEdit) conform(t *value.Type, v value.Value) (value.Value, error) {
	if t == nil {
		if v == nil {
			v = value.Null
		}
		return v, nil
	}
	return e.tx.conform(&model.FieldDef{Name: e.name, Type: t}, v)
}

// --- reading items ---

// Items reads a collection stored item by item.
type Items struct {
	tx *Tx
	it keys.Items
}

// Code returns the collection's type.
func (r *Items) Code() value.Code { return r.it.Of }

// Len returns the number of items.
func (r *Items) Len() int { return r.it.Count }

// Peek returns the item a queue pops next, or null.
func (r *Items) Peek() (value.Value, error) {
	var v value.Value = value.Null
	if r.it.Count == 0 {
		return v, nil
	}
	err := r.tx.scanItems(r.it, func(_, b []byte) (bool, error) {
		var err error
		v, err = value.Decode(b)
		return false, err
	})
	return v, err
}

// Get returns the value for key k of a map, or a set's element equal to
// k; ok is false if there is none.
func (r *Items) Get(k value.Value) (v value.Value, ok bool, err error) {
	if !value.IsKeyable(k) {
		return nil, false, nil
	}
	ik, err := value.Key(k)
	if err != nil {
		return nil, false, wrap(CodeInternal, err)
	}
	b, ok, err := r.tx.get(keys.Item(r.it.ID, ik))
	if err != nil || !ok {
		return nil, false, err
	}
	if r.it.Of == value.CodeMap {
		_, v, err = decodeEntry(b)
	} else {
		v, err = value.Decode(b)
	}
	if err != nil {
		return nil, false, wrap(CodeInternal, err)
	}
	return v, true, nil
}

// EntityItems is EntityField, but returns a collection stored item by
// item as items, leaving v nil.
func (tx *Tx) EntityItems(id value.ID, name string) (kind *model.Kind, v value.Value, items *Items, isEntity bool, err error) {
	kind, v, isEntity, err = tx.entityField(id, name, true)
	if it, ok := v.(keys.Items); ok {
		return kind, nil, &Items{tx, it}, isEntity, err
	}
	return kind, v, nil, isEntity, err
}

// VerifyItems checks that every collection stored item by item has the
// items its record says, and that no item is left without its
// collection. It returns how many collections are stored so.
func (db *DB) VerifyItems() (int, error) {
	n := 0
	err := db.View(func(tx *Tx) error {
		type size struct {
			count int
			bytes int64
		}
		have := map[value.ID]size{}
		err := tx.scan(keys.Prefix(keys.PrefixItem), false, func(k, v []byte) error {
			id := value.ID(k[1 : len(k)-len(keys.ItemKey(k))])
			s := have[id]
			have[id] = size{s.count + 1, s.bytes + int64(len(v))}
			return nil
		})
		if err != nil {
			return err
		}
		err = tx.scan(keys.Prefix(keys.PrefixField), false, func(k, v []byte) error {
			id, name, err := keys.ParseField(k)
			if err != nil {
				return wrap(CodeInternal, err)
			}
			f, err := keys.DecodeField(id, name, v, tx.Catalog())
			if err != nil {
				return wrap(CodeInternal, err)
			}
			it, ok := f.Value.(keys.Items)
			if !ok {
				return nil
			}
			if s := have[it.ID]; s.count != it.Count || s.bytes != it.Bytes {
				return errorf(CodeInternal, "entity %s: %s should have %d items of %d bytes, but has %d of %d",
					id, name, it.Count, it.Bytes, s.count, s.bytes)
			}
			if _, err := tx.whole(it); err != nil { // what a read sees
				return err
			}
			delete(have, it.ID)
			n++
			return nil
		})
		if err != nil {
			return err
		}
		if len(have) > 0 {
			return errorf(CodeInternal, "%d collections' items belong to no field", len(have))
		}
		return nil
	})
	return n, err
}
