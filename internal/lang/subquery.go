package lang

import (
	"slices"

	"github.com/sandgorgon/polydb/value"
)

// Queries inside expressions (spec/rhizome.md §8.8).

// Sub is how a Subquery runs, worked out by the checker.
type Sub struct {
	// Run is the query, with a limit that stops it once its value is
	// known: at one row for exists, at two for a single value (which must
	// not have two).
	Run *Pipeline
	// Outer are the variables of the queries around it that it reads.
	// Without any, it gives the same value for every row.
	Outer []string
	// Many: it is tested for membership, and gives a list of its values.
	Many bool
}

// SubRunner runs subqueries. f is the frame of the expression they are in.
type SubRunner interface {
	Value(q *Subquery, f *Frame) (value.Value, error)
	// Contains reports whether v is one of a Many query's values.
	Contains(q *Subquery, v value.Value, f *Frame) (bool, error)
}

// Equal reports whether a and b are the same for in and has.
func Equal(a, b value.Value) bool { return equal(a, b) }

// outerScope is the scope of an expression with a subquery in it, while
// the subquery is checked.
type outerScope struct {
	sc  *scope
	sub *Sub
	up  *outerScope // of the query around that one
}

// outerVar looks a name up in the queries around the one being checked,
// nearest first, and notes that they are read.
func (c *checker) outerVar(at Pos, name string) (Static, bool, error) {
	for o := c.outer; o != nil; o = o.up {
		t, ok := o.sc.lookup(name)
		if ok {
			c.readsOuter(o, name)
			return t, true, nil
		}
		if o.sc.grouped && !o.sc.inAgg && o.sc.pre != nil {
			if _, ok := o.sc.pre.lookup(name); ok {
				return Static{}, false, errAt(at, "syntax", "%s isn't a group name of the query around this one, so it can't be used here", name)
			}
		}
	}
	return Static{}, false, nil
}

// readsOuter notes that the queries inside o read its variable name.
func (c *checker) readsOuter(o *outerScope, name string) {
	for i := c.outer; ; i = i.up {
		if !slices.Contains(i.sub.Outer, name) {
			i.sub.Outer = append(i.sub.Outer, name)
		}
		if i == o {
			return
		}
	}
}

func (c *checker) outerHas(name string) bool {
	for o := c.outer; o != nil; o = o.up {
		if _, ok := o.sc.lookup(name); ok {
			return true
		}
	}
	return false
}

func (c *checker) outerNames() []string {
	var out []string
	for o := c.outer; o != nil; o = o.up {
		out = append(out, o.sc.order...)
	}
	return out
}

// notOuter refuses to bind a name that a query around this one has bound:
// it would hide it, which is more often a mistake than meant.
func (c *checker) notOuter(at Pos, name string) error {
	if c.outerHas(name) {
		return errAt(at, "constraint", "%s is already bound outside this query; use another name", name)
	}
	return nil
}

// outerColumn finds an expression such as p.name that names a show column
// of a query around this one, where p itself is no longer bound.
func (c *checker) outerColumn(e Expr, sc *scope) (Static, bool) {
	root := e
	for {
		switch x := root.(type) {
		case *FieldExpr:
			root = x.X
			continue
		case *MetaExpr:
			root = x.X
			continue
		case *DocPath:
			root = x.X
			continue
		}
		break
	}
	n, ok := root.(*NameRef)
	if !ok || root == e {
		return Static{}, false
	}
	if _, ok := sc.lookup(n.Name); ok || sc.noRows != "" {
		return Static{}, false
	}
	for o := c.outer; o != nil; o = o.up {
		if _, ok := o.sc.lookup(n.Name); ok {
			return Static{}, false
		}
		if name, ok := o.sc.columns[FormatExpr(e)]; ok {
			c.readsOuter(o, name)
			t := o.sc.vars[name]
			c.info.Types[e] = t
			c.info.Refs[e] = Ref{RefOuter, name}
			return t, true
		}
	}
	return Static{}, false
}

// subquery checks a query inside an expression; many: it is what in or
// has looks in.
func (c *checker) subquery(e *Subquery, sc *scope, many bool) (Static, error) {
	switch {
	case sc.fields != nil:
		return Static{}, errAt(e.P, "syntax", "a check reads only the entity it is on, so it can't use a query")
	case sc.noRows != "" && sc.noRows != "a create":
		return Static{}, errAt(e.P, "syntax", "%s needs a constant value, so it can't use a query", sc.noRows)
	}
	s := &Sub{Many: many}
	run := *e.Query
	run.Steps = slices.Clone(run.Steps)
	o := &outerScope{sc: sc, sub: s, up: c.outer}
	was, nodes := c.outer, c.outerNodes
	c.outer = o
	defer func() { c.outer, c.outerNodes = was, nodes }()
	if e.Pattern {
		run.Steps[0] = c.turned(run.Steps[0].(*Follow))
	}
	var last Step
	if len(run.Steps) > 0 {
		last = run.Steps[len(run.Steps)-1]
	}
	stop := func(n int64) {
		run.Steps = append(run.Steps, &Limit{At: e.At, N: &Lit{At: e.At, Val: value.Int(n)}})
	}
	switch {
	case e.Exists:
		stop(1)
	case !many:
		stop(2)
	}
	s.Run = &run
	c.info.Subs[e] = s
	cols, err := c.pipeline(&run)
	if err != nil {
		return Static{}, err
	}
	if e.Exists {
		return stBool, nil
	}
	if len(cols) != 1 {
		return Static{}, errAt(e.P, "syntax", "a query used as a value needs one column, and this one has %d; end it with | show …", len(cols))
	}
	t := cols[0].Type
	if many {
		return valueOf(value.ListOf(t.asValue())), nil
	}
	if t.Form != FormValue {
		return t, nil
	}
	if _, isShow := last.(*Show); isShow && c.info.Grouped[last] {
		return t, nil // aggregates of everything: always one row
	}
	if !dynamic(t.Type) && t.Type.Code != value.CodeNull {
		t.Type = value.OptionalOf(t.Type)
	}
	return t, nil
}

// turned returns an exists pattern to start at its last node if only that
// one is bound: matching starts at the first node, and whether there is a
// match is the same from either end.
func (c *checker) turned(st *Follow) *Follow {
	p := st.Pattern
	bound := func(n *PNode) bool { return n.Handle != "" || n.ID != nil || c.outerHas(n.Var) }
	if bound(p.Nodes[0]) || !bound(p.Nodes[len(p.Nodes)-1]) {
		return st
	}
	out := *st
	out.Pattern = &Pattern{Nodes: slices.Clone(p.Nodes), Edges: make([]*Edge, 0, len(p.Edges))}
	slices.Reverse(out.Pattern.Nodes)
	for _, e := range slices.Backward(p.Edges) {
		t := *e
		switch e.Dir {
		case DirIn:
			t.Dir = DirOut
		case DirOut:
			t.Dir = DirIn
		}
		out.Pattern.Edges = append(out.Pattern.Edges, &t)
	}
	return &out
}
