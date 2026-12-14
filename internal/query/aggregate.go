package query

import (
	"github.com/sandgorgon/polydb/internal/lang"
)

// Aggregates are worked out as rows are read (spec/rhizome.md §7.2): each
// group keeps a running result of every aggregate the steps after it use,
// not its rows. When the steps before the grouping need no row but the
// one they work on, the rows aren't kept at all, so summing a million of
// them takes the memory of one group.

// groupAggs are a group's aggregates.
type groupAggs struct {
	by    map[*lang.Call]*lang.Agg
	list  []*lang.Agg // each once
	bytes int64       // what they hold, about
}

// aggBytes estimates what an aggregate takes.
const aggBytes = 160

// keptRelations is how much memory the relations that passing rows bound
// may take before they are dropped.
const keptRelations = 16 << 20

// grouper collects the rows reaching a group by, or a step that
// aggregates them all, into groups.
type grouper struct {
	x     *executor
	st    lang.Step
	keys  []lang.Expr // none when the step makes one group
	names []string
	calls []*lang.Call // the aggregates used, equal ones once
	same  map[*lang.Call]int
	index map[string]int
	out   []prow
	n     int
	held  int64
	relay bool // rows pass through, so the groups are all there is to count
	keep  bool // keep each group's rows, and aggregate them when asked
}

// aggregateAt returns the index of the step that groups the rows, when
// the steps from first up to it can pass rows on one at a time.
func (x *executor) aggregateAt(pl *lang.Pipeline, first int) (int, bool) {
	if x.ctx.NoStream {
		return 0, false
	}
	for i := first; i < len(pl.Steps); i++ {
		st := pl.Steps[i]
		if x.info.Grouped[st] {
			return i, true
		}
		switch st.(type) {
		case *lang.GroupBy:
			return i, true
		case *lang.Where, *lang.Follow, *lang.Let, *lang.Show, *lang.Skip:
		default:
			return 0, false
		}
	}
	return 0, false
}

// newGrouper prepares to group the rows reaching step at.
func (x *executor) newGrouper(pl *lang.Pipeline, at int) *grouper {
	g := &grouper{x: x, st: pl.Steps[at], same: map[*lang.Call]int{}, index: map[string]int{},
		keep: x.ctx.NoStream}
	if by, ok := g.st.(*lang.GroupBy); ok {
		for _, k := range by.Keys {
			g.keys = append(g.keys, k.Expr)
			g.names = append(g.names, k.Name)
		}
	} else {
		g.out = []prow{{vars: lang.Row{}}}
	}
	seen := map[string]int{}
	find := func(e lang.Expr) {
		lang.Walk(e, func(e lang.Expr) bool {
			if !lang.IsAggregate(e) {
				return true
			}
			call, text := e.(*lang.Call), lang.FormatExpr(e)
			i, ok := seen[text]
			if !ok {
				i = len(g.calls)
				seen[text] = i
				g.calls = append(g.calls, call)
			}
			g.same[call] = i
			return false
		})
	}
	// The groups last until a show, whose columns the later steps read.
steps:
	for _, st := range pl.Steps[at:] {
		switch st := st.(type) {
		case *lang.Where:
			find(st.Cond)
		case *lang.Having:
			find(st.Cond)
		case *lang.Let:
			find(st.Value)
		case *lang.Sort:
			for _, k := range st.Keys {
				find(k.Expr)
			}
		case *lang.Distinct:
			for _, e := range st.Exprs {
				find(e)
			}
		case *lang.Infer:
			if st.Relate.Edge.Props != nil {
				find(st.Relate.Edge.Props)
			}
		case *lang.Show:
			for _, it := range st.Items {
				find(it.Expr)
			}
			break steps
		}
	}
	if len(g.out) > 0 && !g.keep {
		g.out[0].aggs = g.newAggs()
	}
	return g
}

func (g *grouper) newAggs() *groupAggs {
	a := &groupAggs{by: map[*lang.Call]*lang.Agg{}, bytes: int64(len(g.calls)) * aggBytes}
	for _, c := range g.calls {
		a.list = append(a.list, lang.NewAgg(c))
	}
	for c, i := range g.same {
		a.by[c] = a.list[i]
	}
	return a
}

// add counts a row in its group.
func (g *grouper) add(r prow) error {
	x, at := g.x, 0
	if err := x.tick(g.st); err != nil {
		return err
	}
	if len(g.keys) > 0 {
		ks, err := x.evalAllLazy(g.keys, r)
		if err != nil {
			return err
		}
		key, err := rowKey(g.st, ks)
		if err != nil {
			return err
		}
		i, ok := g.index[key]
		if !ok {
			vars := lang.Row{}
			for j, n := range g.names {
				vars[n] = ks[j]
			}
			i = len(g.out)
			g.index[key] = i
			nr := prow{vars: vars}
			if !g.keep {
				nr.aggs = g.newAggs()
				g.held += rowSize(vars) + int64(len(key)) + nr.aggs.bytes
			}
			g.out = append(g.out, nr)
		}
		at = i
	}
	if g.keep {
		g.out[at].group = append(g.out[at].group, r.vars)
		return nil
	}
	aggs := g.out[at].aggs
	f := r.frame()
	for _, a := range aggs.list {
		if v := a.Add(x.ev, f); v != nil {
			n := scalarSize + valueSize(v)
			aggs.bytes += n
			g.held += n
		}
	}
	if g.n++; !g.relay || g.n%boundCheckEvery != 0 {
		return nil // the rows are counted, and the groups once they're done
	}
	if x.graph.relBytes > keptRelations {
		// No row kept refers to them. One being worked on reads its
		// relation again if it needs to.
		clear(x.graph.rels)
		x.graph.relBytes = 0
	}
	if err := x.budget.Hold(g.held); err != nil {
		return errAt(g.st, "limit", "%v", err)
	}
	return nil
}

// relayTo runs f with the rows bound passing through, not kept.
func (x *executor) relayTo(f func() error) error {
	was := x.passing
	x.passing = true
	defer func() { x.passing = was }()
	return f()
}

// group groups rows a step before needed whole.
func (x *executor) group(pl *lang.Pipeline, at int, rows []prow) ([]prow, []string, error) {
	g := x.newGrouper(pl, at)
	for _, r := range rows {
		if err := g.add(r); err != nil {
			return nil, nil, err
		}
	}
	return g.out, g.names, nil
}
