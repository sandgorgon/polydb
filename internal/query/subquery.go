package query

import (
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/value"
)

// Queries inside expressions (spec/rhizome.md §8.8). One runs as an
// ordinary pipeline each time its expression is evaluated, with the
// variables it reads of the query around it in Evaluator.Outer, where the
// planner takes them for constants: an index answers q.author = p. One
// that reads none runs once, and its value is kept for the statement.

// subResult is a query's value.
type subResult struct {
	v     value.Value
	items []value.Value       // all the values, when many
	keys  map[string]struct{} // those with a key, when there are many
	rest  []value.Value       // the others
}

// subKeyMin is the least values worth looking up by key.
const subKeyMin = 16

// Value implements lang.SubRunner.
func (x *executor) Value(q *lang.Subquery, f *lang.Frame) (value.Value, error) {
	r, err := x.sub(q, f)
	if err != nil {
		return nil, err
	}
	return r.v, nil
}

// Contains implements lang.SubRunner.
func (x *executor) Contains(q *lang.Subquery, v value.Value, f *lang.Frame) (bool, error) {
	r, err := x.sub(q, f)
	if err != nil {
		return false, err
	}
	in := r.items
	if r.keys != nil {
		if k, ok := subKey(v); ok {
			if _, found := r.keys[k]; found {
				return true, nil
			}
			in = r.rest
		}
	}
	for _, item := range in {
		if lang.Equal(item, v) {
			return true, nil
		}
	}
	return false, nil
}

// subKey returns a key that equal values share and others don't. ok is
// false for values without one, which are compared one by one.
func subKey(v value.Value) (string, bool) {
	if fl, ok := v.(value.Float); ok && fl != fl {
		return "", false
	}
	k, code, ok := hashKey(nil, v)
	return string(append(k, byte(code))), ok
}

// sub runs a query in an expression evaluated on f, or returns what it
// gave before if nothing it reads can have changed.
func (x *executor) sub(q *lang.Subquery, f *lang.Frame) (*subResult, error) {
	if r, ok := x.subs[q]; ok {
		return r, nil
	}
	s := x.info.Subs[q]
	if s == nil {
		return nil, errAt(q, "internal", "executor: a query wasn't checked")
	}
	r, err := x.runSub(q, s, f)
	if err != nil || len(s.Outer) > 0 {
		return r, err
	}
	size := int64(scalarSize)
	for _, v := range r.items {
		size += valueSize(v)
	}
	if len(r.items) >= subKeyMin {
		r.keys = make(map[string]struct{}, len(r.items))
		for _, v := range r.items {
			if k, ok := subKey(v); ok {
				r.keys[k] = struct{}{}
				size += int64(len(k)) + scalarSize
			} else {
				r.rest = append(r.rest, v)
			}
		}
	}
	if err := x.budget.Reserve(size); err != nil {
		return nil, errAt(q, "limit", "%v", err)
	}
	if x.subs == nil {
		x.subs = map[*lang.Subquery]*subResult{}
	}
	x.subs[q] = r
	return r, nil
}

func (x *executor) runSub(q *lang.Subquery, s *lang.Sub, f *lang.Frame) (*subResult, error) {
	if err := x.tick(q); err != nil {
		return nil, err
	}
	var outer lang.Row
	if len(s.Outer) > 0 {
		outer = make(lang.Row, len(s.Outer))
		for _, n := range s.Outer {
			v, ok := f.Row[n]
			if !ok {
				v = x.ev.Outer[n]
			}
			outer[n] = v
		}
	}
	// The statement's trace and plan are of the query around this one.
	ctx := *x.ctx
	ctx.Trace, ctx.Planned = nil, nil
	prevCtx, prevOuter, prevPassing, prevBound := x.ctx, x.ev.Outer, x.passing, x.bound
	x.ctx, x.ev.Outer, x.passing, x.bound = &ctx, outer, false, 0
	held := x.budget.Nest()
	defer func() {
		x.budget.Unnest(held)
		x.ctx, x.ev.Outer, x.passing, x.bound = prevCtx, prevOuter, prevPassing, prevBound
	}()
	rows, _, _, _, err := x.pipeline(s.Run)
	if err != nil {
		return nil, err
	}
	if q.Exists {
		return &subResult{v: value.Bool(len(rows) > 0)}, nil
	}
	col := x.info.Columns[s.Run][0].Name
	get := func(r prow) value.Value {
		if v := r.vars[col]; v != nil {
			return v
		}
		return value.Null
	}
	if !s.Many {
		switch len(rows) {
		case 0:
			return &subResult{v: value.Null}, nil
		case 1:
			return &subResult{v: get(rows[0])}, nil
		}
		return nil, errAt(q, "constraint", "a query used as a value gave more than one row; use limit 1, an aggregate such as max(…) or collect(…), or test it with in or exists")
	}
	out := &subResult{items: make([]value.Value, len(rows))}
	for i, r := range rows {
		if out.items[i], err = x.ev.Load(q, get(r)); err != nil {
			return nil, err
		}
	}
	if out.v, err = value.NewList(out.items...); err != nil {
		return nil, fail(q, err)
	}
	return out, nil
}
