package lang

import "github.com/sandgorgon/polydb/value"

// Large queues, sets and maps are stored item by item (types.md §13.2).
// Reading such a field builds the whole value; the length, the next item
// of a queue, and looking one thing up in a set or map need only a read
// or two, so those go through Items when the collection is written
// directly as a field: len(p.tasks), p.scores["a"], x in p.tags.

// Items reads a collection stored item by item.
type Items interface {
	Code() value.Code
	Len() int
	// Peek returns the item a queue pops next, or null.
	Peek() (value.Value, error)
	// Get returns a map's value for k, or a set's element equal to k.
	Get(k value.Value) (v value.Value, ok bool, err error)
}

// ItemsGraph is a Graph that can read collections by item. FieldItems
// returns nil when the field isn't one stored so; Field then reads it.
type ItemsGraph interface {
	FieldItems(id value.ID, name string) (Items, error)
}

// items returns the collection e names if it is a field stored item by
// item, or nil; then e is to be evaluated as usual.
func (ev *Evaluator) items(e Expr, f *Frame) (Items, error) {
	g, ok := ev.Graph.(ItemsGraph)
	if !ok {
		return nil, nil
	}
	if t, ok := ev.Info.Types[e]; ok && t.Type != nil {
		switch c := t.Type.Code; {
		case c == value.CodeSet, c == value.CodeMap, c == value.CodeAny, c == value.CodeUnion, c.IsQueue():
		default:
			return nil, nil
		}
	}
	switch x := e.(type) {
	case *FieldExpr:
		// Only a plain owner, which costs nothing to evaluate again.
		switch x.X.(type) {
		case *NameRef, *HandleRef:
		default:
			return nil, nil
		}
		owner, err := ev.EvalLazy(x.X, f)
		if err != nil {
			return nil, nil // evaluating e reports it
		}
		if id, ok := nodeID(owner); ok {
			return g.FieldItems(id, x.Name)
		}
	case *NameRef:
		if r := ev.Info.Refs[x]; r.Kind == RefField && f.Fields == nil && f.HasTarget {
			return g.FieldItems(f.Target, r.Name)
		}
	}
	return nil, nil
}

// itemAt reads x[i] for a map stored item by item; done is false when x
// isn't one.
func (ev *Evaluator) itemAt(x, i Expr, f *Frame) (v value.Value, ok, done bool, err error) {
	it, err := ev.items(x, f)
	if err != nil || it == nil || it.Code() != value.CodeMap {
		return nil, false, err != nil, err
	}
	k, err := ev.Eval(i, f)
	if err != nil {
		return nil, false, true, err
	}
	if value.IsNull(k) {
		return value.Null, false, true, nil
	}
	v, ok, err = it.Get(k)
	return orNull(v), ok, true, err
}

// itemIn evaluates membership in a set or map stored item by item; done
// is false when coll isn't one.
func (ev *Evaluator) itemIn(e *Binary, f *Frame) (v value.Value, done bool, err error) {
	coll, elem := e.X, e.Y
	if e.Op == "in" || e.Op == "not in" {
		coll, elem = e.Y, e.X
	}
	it, err := ev.items(coll, f)
	if err != nil {
		return nil, true, err
	}
	if it == nil || it.Code() != value.CodeSet && it.Code() != value.CodeMap {
		return nil, false, nil
	}
	x, err := ev.Eval(elem, f)
	if err != nil {
		return nil, true, err
	}
	_, ok, err := it.Get(x)
	if err == nil && !ok {
		// A ref also finds its ID, and an ID its ref.
		switch k := x.(type) {
		case value.Ref:
			_, ok, err = it.Get(k.Target)
		case value.ID:
			_, ok, err = it.Get(value.Ref{Target: k})
		}
	}
	return value.Bool(ok == (e.Op != "not in")), true, err
}
