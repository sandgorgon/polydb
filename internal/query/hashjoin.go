package query

import (
	"bytes"
	"slices"

	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/value"
)

// A hash join finds a variable's entities for each row of the earlier
// variables when no index does. The level's own candidates (its scan, or
// a constant index range) are read once and kept in a table by the values
// the linking equalities compare, so each row looks its matches up
// instead of trying every candidate.
//
// The table only narrows the candidates: the conditions are still checked
// on each one found. An entity whose value has no key (null, a collection,
// a large value, an error) is a candidate for every row, and a row whose
// value has none, or is of another type than the table's, tries them all.
// So rows and errors are the ones trying every candidate gives.
type hashJoin struct {
	conds      []lang.Expr // the equalities: keys[i] = vals[i]
	keys, vals []lang.Expr // what reads this variable, and the earlier ones

	table map[string][]value.ID
	rest  []value.ID   // entities without a key
	codes []value.Code // each key's type; refs count as ids, numbers as ints
	mixed bool         // some key has values of several types
}

// hashMin is the least candidates worth a table.
const hashMin = 8

// Estimates, in bytes, of what a level's kept candidates take.
const (
	idBytes        = 16
	hashEntryBytes = 96
)

// hashFor returns the hash join the facts allow on a level, or nil.
func (pc *planner) hashFor(lv *level, facts []fact) *hashJoin {
	h := &hashJoin{}
	for _, f := range facts {
		if f.op != "=" || slices.Contains(h.conds, f.cond) || f.cond == lv.path.cond {
			continue
		}
		if d := pc.deps(f.key); len(d) != 1 || d[0] != lv.kv.Var || len(pc.deps(f.val)) == 0 {
			continue
		}
		h.conds = append(h.conds, f.cond)
		h.keys = append(h.keys, f.key)
		h.vals = append(h.vals, f.val)
	}
	if len(h.conds) == 0 {
		return nil
	}
	return h
}

// hashKey appends the key of an equality's value to key. ok is false for
// values without one.
func hashKey(key []byte, v value.Value) ([]byte, value.Code, bool) {
	if r, isRef := v.(value.Ref); isRef {
		v = r.Target // equal to the ID
	}
	if _, isLazy := v.(value.Lazy); isLazy || value.IsNull(v) || !scalarCode(v.Code()) || longValue(v) {
		return key, 0, false
	}
	c := v.Code()
	switch c {
	case value.CodeBigInt, value.CodeFloat, value.CodeDecimal:
		c = value.CodeInt // numbers compare by value, and key alike when equal
	}
	k, err := value.Key(v)
	return append(key, k...), c, err == nil
}

// build fills the table from ids.
func (x *executor) build(pl *lang.Pipeline, lv *level, ids []value.ID) error {
	h := lv.hash
	h.table = map[string][]value.ID{}
	h.codes = make([]value.Code, len(h.keys))
	f := &lang.Frame{Row: lang.Row{}}
	var key []byte
	for i, id := range ids {
		if err := x.tick(pl); err != nil {
			return err
		}
		if i%1024 == 0 {
			if err := x.reserve(pl, lv, 1024*hashEntryBytes); err != nil {
				return err
			}
		}
		f.Row[lv.kv.Var] = value.Ref{Target: id}
		key = key[:0]
		keyed := true
		for j, e := range h.keys {
			v, err := x.ev.EvalLazy(e, f)
			if err != nil {
				keyed = false
				break
			}
			var c value.Code
			if key, c, keyed = hashKey(key, v); !keyed {
				break
			}
			h.mixed = h.mixed || h.codes[j] != 0 && h.codes[j] != c
			h.codes[j] = c
		}
		if !keyed {
			h.rest = append(h.rest, id)
			continue
		}
		h.table[string(key)] = append(h.table[string(key)], id)
	}
	return nil
}

// probe returns the candidates for a row: those of all whose keys equal
// the row's values, and those without keys.
func (x *executor) probe(h *hashJoin, f *lang.Frame, all []value.ID) []value.ID {
	if h.mixed {
		return all
	}
	var key []byte
	for j, e := range h.vals {
		v, err := x.ev.EvalLazy(e, f)
		if err != nil {
			return all
		}
		if value.IsNull(v) {
			return h.rest // only a null equals it
		}
		var c value.Code
		var ok bool
		if key, c, ok = hashKey(key, v); !ok || h.codes[j] != 0 && h.codes[j] != c {
			return all
		}
	}
	found := h.table[string(key)]
	if len(h.rest) == 0 {
		return found
	}
	out := slices.Concat(found, h.rest)
	slices.SortFunc(out, func(a, b value.ID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

// reserve counts memory a level keeps until its plan has run.
func (x *executor) reserve(pl *lang.Pipeline, lv *level, n int64) error {
	if err := x.budget.Reserve(n); err != nil {
		return errAt(pl, "limit", "%v", err)
	}
	lv.reserved += n
	return nil
}

// levelCandidates is candidates for a level below the first: the ones
// that don't depend on the row are found once, and kept.
func (x *executor) levelCandidates(pl *lang.Pipeline, lv *level, f *lang.Frame) ([]value.ID, error) {
	if lv.path.dep {
		return x.candidates(pl, lv, f)
	}
	if !lv.kept {
		ids, err := x.candidates(pl, lv, f)
		if err != nil {
			return nil, err
		}
		if err := x.reserve(pl, lv, idBytes*int64(len(ids))); err != nil {
			return nil, err
		}
		if lv.hash != nil {
			if err := x.build(pl, lv, ids); err != nil {
				return nil, err
			}
		}
		lv.all, lv.kept = ids, true
	}
	if lv.hash != nil {
		return x.probe(lv.hash, f, lv.all), nil
	}
	return lv.all, nil
}
