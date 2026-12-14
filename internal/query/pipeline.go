package query

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/value"
)

// prow is a pipeline row: its variables and, after grouping, the rows of
// its group for aggregates.
type prow struct {
	vars  lang.Row
	group []lang.Row
	aggs  *groupAggs // or the group's aggregates, without its rows
}

func (r prow) frame() *lang.Frame {
	f := &lang.Frame{Row: r.vars, Group: r.group}
	if r.aggs != nil {
		f.Aggs = r.aggs.by
	}
	return f
}

// with returns a copy of r's variables with name bound to v.
func (r prow) with(name string, v value.Value) prow {
	vars := maps.Clone(r.vars)
	if vars == nil {
		vars = lang.Row{}
	}
	vars[name] = v
	return prow{vars: vars, group: r.group, aggs: r.aggs}
}

// query runs a pipeline and builds its result.
func (x *executor) query(pl *lang.Pipeline) (*Result, error) {
	rows, _, affected, dataOnly, err := x.pipeline(pl)
	if err != nil {
		return nil, err
	}
	res := &Result{Affected: affected}
	if dataOnly {
		return res, nil
	}
	if max := x.ctx.Settings.MaxRows; max > 0 && len(rows) > max {
		return nil, errAt(pl, "limit", "the result has more than %d rows (max_rows); add a limit step or raise max_rows", max)
	}
	for _, c := range x.info.Columns[pl] {
		if pl.AsOf != nil && (c.Type.Form == lang.FormEntity || c.Type.Form == lang.FormNode || c.Type.Form == lang.FormRelation) {
			return nil, errAt(pl, "unsupported", "an as of query shows fields (like p.name), not whole entities or relations: %s", c.Name)
		}
		res.Columns = append(res.Columns, Column{c.Name, c.Type})
	}
	for _, r := range rows {
		cells := make([]any, len(res.Columns))
		for i, c := range res.Columns {
			cell, err := x.cell(r.vars[c.Name], c.Type)
			if err != nil {
				return nil, fail(pl, err)
			}
			cells[i] = cell
		}
		res.Rows = append(res.Rows, cells)
	}
	return res, nil
}

// pipeline runs a pipeline's source and steps. It returns the rows, the
// current column names, the number of changes made by data steps, and
// whether the pipeline ended with a data step that returns no rows.
func (x *executor) pipeline(pl *lang.Pipeline) ([]prow, []string, int, bool, error) {
	if pl.AsOf != nil {
		restore, err := x.asOf(pl)
		if err != nil {
			return nil, nil, 0, false, err
		}
		defer restore()
	}
	began := time.Now()
	names, consumed, run, err := x.openSource(pl)
	if err != nil {
		return nil, nil, 0, false, err
	}
	var rows []prow
	streamed := -1          // the last step the stream ran, if it ran
	var collapsed lang.Step // the step whose aggregates have been worked out
	if at, ok := x.aggregateAt(pl, consumed); ok {
		g := x.newGrouper(pl, at)
		g.relay = true
		last := at - 1
		var passed []int
		err := x.relayTo(func() (err error) {
			passed, err = x.streamTo(pl.Steps[consumed:at], run, g.add)
			return err
		})
		if err != nil {
			return nil, nil, 0, false, err
		}
		rows = g.out
		if _, isGroupBy := pl.Steps[at].(*lang.GroupBy); isGroupBy {
			last, names = at, g.names
			passed = append(passed, len(rows))
		} else {
			collapsed, names = pl.Steps[at], nil
		}
		if err := x.hold(pl.Steps[at], rows); err != nil {
			return nil, nil, 0, false, err
		}
		if x.ctx.Trace != nil {
			x.ctx.Trace(nil, passed[0], time.Since(began))
			for i := 0; i < consumed; i++ {
				x.ctx.Trace(pl.Steps[i], passed[0], 0)
			}
			for i := consumed; i <= last; i++ {
				x.ctx.Trace(pl.Steps[i], passed[i-consumed+1], -1)
			}
		}
		streamed = max(last, consumed-1)
	} else if last, ok := x.streamUntil(pl, consumed); ok {
		var passed []int
		if rows, names, passed, err = x.stream(pl, run, names, consumed, last); err == nil {
			err = x.hold(pl.Steps[last], rows)
		}
		if err != nil {
			return nil, nil, 0, false, err
		}
		if x.ctx.Trace != nil {
			x.ctx.Trace(nil, passed[0], time.Since(began))
			for i := 0; i < consumed; i++ {
				x.ctx.Trace(pl.Steps[i], passed[0], 0)
			}
			for i := consumed; i <= last; i++ {
				x.ctx.Trace(pl.Steps[i], passed[i-consumed+1], -1)
			}
		}
		streamed = last
	} else {
		err = run(func(r prow) error { rows = append(rows, r); return nil })
		if err == nil {
			err = x.hold(pl, rows)
		}
		if err != nil {
			return nil, nil, 0, false, err
		}
		if x.ctx.Trace != nil {
			x.ctx.Trace(nil, len(rows), time.Since(began))
		}
	}
	affected, dataOnly := 0, false
	for i, st := range pl.Steps {
		if i <= streamed {
			continue
		}
		if i < consumed { // the source applied it
			if x.ctx.Trace != nil {
				x.ctx.Trace(st, len(rows), 0)
			}
			continue
		}
		began = time.Now()
		if x.info.Grouped[st] && st != collapsed {
			rows, names, err = x.group(pl, i, rows)
			if err != nil {
				return nil, nil, 0, false, err
			}
		}
		switch st := st.(type) {
		case *lang.Where:
			rows, err = x.filter(rows, st.Cond)
		case *lang.Having:
			rows, err = x.filter(rows, st.Cond)
		case *lang.Follow:
			rows, err = x.follow(st, rows)
			names = appendNew(names, x.patternNames(st)...)
		case *lang.Let:
			for i, r := range rows {
				var v value.Value
				if v, err = x.eval(st.Value, r.frame()); err != nil {
					break
				}
				rows[i] = r.with(st.Name, v)
			}
			names = appendNew(names, st.Name)
		case *lang.GroupBy:
			rows, names, err = x.group(pl, i, rows)
		case *lang.Sort:
			err = x.sort(st, rows)
		case *lang.Distinct:
			rows, err = x.distinct(st, rows)
		case *lang.Skip:
			var n int
			if n, err = x.count(st.N); err == nil {
				rows = rows[min(n, len(rows)):]
			}
		case *lang.Limit:
			var n int
			if n, err = x.count(st.N); err == nil {
				rows = rows[:min(n, len(rows))]
			}
		case *lang.Show:
			rows, names, err = x.show(st, rows)
		case *lang.Bind:
			err = x.bind(st, rows)
		case *lang.UnionStep:
			var sub []prow
			var subNames []string
			if sub, subNames, _, _, err = x.pipeline(st.Pipeline); err == nil {
				for _, r := range sub {
					vars := lang.Row{}
					for i, n := range names {
						if i < len(subNames) {
							vars[n] = r.vars[subNames[i]]
						}
					}
					rows = append(rows, prow{vars: vars})
				}
			}
		case *lang.Infer:
			err = x.infer(st, rows)
			rows = nil
		case *lang.DataStep:
			var n int
			rows, n, dataOnly, err = x.dataStep(st, rows)
			affected += n
			if pop, ok := st.Stmt.(*lang.Pop); ok && pop.As != "" {
				names = appendNew(names, pop.As)
			}
		}
		if err == nil {
			err = x.hold(st, rows)
		}
		if err != nil {
			return nil, nil, 0, false, err
		}
		if x.ctx.Trace != nil {
			x.ctx.Trace(st, len(rows), time.Since(began))
		}
	}
	return rows, names, affected, dataOnly, nil
}

func appendNew(names []string, add ...string) []string {
	for _, n := range add {
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// patternNames lists the variables a follow or match step may bind, in
// the order the checker binds them.
func (x *executor) patternNames(st *lang.Follow) []string {
	var out []string
	for _, n := range st.Pattern.Nodes {
		if !slices.Contains(x.info.OuterNodes[st], n.Var) {
			out = append(out, n.Var)
		}
	}
	for _, e := range st.Pattern.Edges {
		out = append(out, e.Var)
	}
	return append(out, st.PathVar)
}

// ===== Source =====

// openSource prepares a pipeline's source: the variables it binds, the
// number of leading where steps it applies itself, and run, which passes
// its rows to emit in order, one at a time, and stops at the first error
// emit returns.
func (x *executor) openSource(pl *lang.Pipeline) ([]string, int, func(emit func(prow) error) error, error) {
	src := &pl.Source
	if src.Start == nil && len(src.Vars) == 0 { // an exists pattern: one row
		return nil, 0, func(emit func(prow) error) error { return emit(prow{vars: lang.Row{}}) }, nil
	}
	if n, ok := src.Start.(*lang.NameRef); ok {
		if v, err := x.eval(n, nil); err != nil || value.IsNull(v) { // from nothing
			return []string{src.StartAs}, 0, func(func(prow) error) error { return nil }, err
		}
	}
	if src.Start != nil {
		id, n, err := x.target(src.Start, nil)
		if err != nil {
			return nil, 0, nil, err
		}
		if n == model.NodeEntity {
			if err := x.needVisible(src.Start, id); err != nil {
				return nil, 0, nil, err
			}
		}
		run := func(emit func(prow) error) error {
			return emit(prow{vars: lang.Row{src.StartAs: nodeValue(id, n)}})
		}
		return []string{src.StartAs}, 0, run, nil
	}
	var names []string
	for _, kv := range src.Vars {
		names = append(names, kv.Var)
	}
	p, err := x.planSource(pl)
	if err != nil {
		return nil, 0, nil, err
	}
	if p != nil && !x.ctx.NoPlanner {
		run := func(emit func(prow) error) error {
			err := x.runPlan(pl, p, emit)
			if err == nil || err == errEnough { // stopped early: what it read still counts
				if rerr := x.reportPlan(pl, p); rerr != nil {
					return rerr
				}
			}
			return err
		}
		return names, p.consumed, run, nil
	}
	// Without a plan: every combination of the variables' entities, the
	// first variable outermost. The first is read as rows are wanted; the
	// others are read whole first.
	run := func(emit func(prow) error) error {
		if kv := src.Vars[0]; src.In == nil && kv.Kind != "" {
			k, _ := x.tx.Catalog().Kind(kv.Kind)
			if err := x.need(pl, security.Read, k); err != nil {
				return err
			}
		}
		rest := make([][]value.Value, len(src.Vars))
		for i := 1; i < len(src.Vars); i++ {
			err := x.eachCandidate(pl, src.Vars[i], func(c value.Value) error {
				rest[i] = append(rest[i], c)
				return nil
			})
			if err != nil {
				return err
			}
		}
		var nest func(i int, r prow) error
		nest = func(i int, r prow) error {
			if i == len(src.Vars) {
				return emit(r)
			}
			for _, c := range rest[i] {
				if err := nest(i+1, r.with(src.Vars[i].Var, c)); err != nil {
					return err
				}
			}
			return nil
		}
		return x.eachCandidate(pl, src.Vars[0], func(c value.Value) error {
			return nest(1, prow{vars: lang.Row{}}.with(src.Vars[0].Var, c))
		})
	}
	return names, 0, run, nil
}

// eachCandidate calls fn with each entity (as a ref) a source variable
// may bind, without a plan, until fn returns an error.
func (x *executor) eachCandidate(pl *lang.Pipeline, kv lang.KindVar, fn func(value.Value) error) error {
	src := &pl.Source
	if src.In != nil {
		cands, err := x.inList(src.In, kv.Kind)
		if err != nil {
			return err
		}
		for _, c := range cands {
			if err := fn(c); err != nil {
				return err
			}
		}
		return nil
	}
	var stop error
	filter := false
	if kv.Kind != "" {
		k, _ := x.tx.Catalog().Kind(kv.Kind)
		if err := x.need(pl, security.Read, k); err != nil {
			return err
		}
	} else {
		filter = x.ctx.Access != nil
	}
	entities := x.tx.Entities
	if x.past != nil {
		entities = x.past.Entities
	}
	err := entities(kv.Kind, func(id value.ID) bool {
		if stop = x.tick(pl); stop != nil {
			return false
		}
		if filter {
			var ok bool
			if x.past != nil {
				_, ok, stop = (&pastGraph{a: x.past, g: x.graph}).entity(id)
			} else {
				_, ok, stop = x.graph.kindOf(id)
			}
			if stop != nil || !ok {
				return stop == nil
			}
		}
		stop = fn(value.Ref{Target: id})
		return stop == nil
	})
	if stop != nil {
		return stop
	}
	return fail(pl, err)
}

// inList evaluates find … in: entities (as refs) from a collection of
// entities, refs or ids, keeping those of the kind.
func (x *executor) inList(e lang.Expr, kind string) ([]value.Value, error) {
	v, err := x.eval(e, nil)
	if err != nil {
		return nil, err
	}
	var vs []value.Value
	switch c := v.(type) {
	case value.List:
		vs = c.Values()
	case value.Set:
		vs = c.Values()
	case value.Array:
		vs = c.Values()
	default:
		if value.IsNull(v) {
			return nil, nil
		}
		return nil, errAt(e, "type", "find … in needs a list or set, not %s", v.Code())
	}
	var out []value.Value
	seen := map[value.ID]bool{}
	for _, item := range vs {
		var id value.ID
		switch it := item.(type) {
		case value.Ref:
			id = it.Target
		case value.ID:
			id = it
		default:
			if value.IsNull(item) {
				continue
			}
			return nil, errAt(e, "type", "find … in needs entities, refs or ids, not %s", item.Code())
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		var k *model.Kind
		var ok bool
		var err error
		if x.past != nil {
			k, ok, err = (&pastGraph{a: x.past, g: x.graph}).entity(id)
		} else {
			k, ok, err = x.graph.kindOf(id)
		}
		if err != nil {
			return nil, fail(e, err)
		}
		if ok && (kind == "" || k != nil && k.Name == kind) {
			out = append(out, value.Ref{Target: id})
		}
	}
	return out, nil
}

// ===== Steps =====

func (x *executor) filter(rows []prow, cond lang.Expr) ([]prow, error) {
	var out []prow
	for _, r := range rows {
		if err := x.tick(cond); err != nil {
			return nil, err
		}
		ok, err := x.ev.Cond(cond, r.frame())
		if err != nil {
			return nil, fail(cond, err)
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// rowKey encodes values for grouping and distinct: equal values give
// equal keys, including numbers of different types (1 and 1.0). Large
// text and bytes key by their start and hash, so they aren't loaded.
func rowKey(n lang.Node, vs []value.Value) (string, error) {
	var b strings.Builder
	for _, v := range vs {
		var k []byte
		if value.IsKeyable(v) {
			var err error
			if k, err = value.Key(v); err != nil {
				return "", errAt(n, "internal", "reading a large value: %v", err)
			}
		} else {
			k = value.Encode(v)
		}
		b.WriteString(string(k))
		b.WriteByte(0xff)
	}
	return b.String(), nil
}

func (x *executor) evalAll(es []lang.Expr, r prow) ([]value.Value, error) {
	out := make([]value.Value, len(es))
	for i, e := range es {
		var err error
		if out[i], err = x.eval(e, r.frame()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// evalAllLazy is evalAll leaving large values unread.
func (x *executor) evalAllLazy(es []lang.Expr, r prow) ([]value.Value, error) {
	out := make([]value.Value, len(es))
	for i, e := range es {
		var err error
		if out[i], err = x.evalLazy(e, r.frame()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (x *executor) sort(st *lang.Sort, rows []prow) error {
	keys := make([][]value.Value, len(rows))
	exprs := make([]lang.Expr, len(st.Keys))
	for i, k := range st.Keys {
		exprs[i] = k.Expr
	}
	for i, r := range rows {
		var err error
		if keys[i], err = x.evalAllLazy(exprs, r); err != nil {
			return err
		}
	}
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	// Large keys are compared a piece at a time (lang.Evaluator.Order).
	var failed error
	slices.SortStableFunc(idx, func(a, b int) int {
		for j, k := range st.Keys {
			c, err := x.ev.Order(st, keys[a][j], keys[b][j])
			if err != nil && failed == nil {
				failed = fail(st, err)
			}
			if k.Desc {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
	if failed != nil {
		return failed
	}
	sorted := make([]prow, len(rows))
	for i, j := range idx {
		sorted[i] = rows[j]
	}
	copy(rows, sorted)
	return nil
}

func (x *executor) distinct(st *lang.Distinct, rows []prow) ([]prow, error) {
	seen := map[string]bool{}
	var out []prow
	for _, r := range rows {
		var vs []value.Value
		if len(st.Exprs) > 0 {
			var err error
			if vs, err = x.evalAllLazy(st.Exprs, r); err != nil {
				return nil, err
			}
		} else {
			for _, n := range slices.Sorted(maps.Keys(r.vars)) {
				vs = append(vs, value.MustText(n), r.vars[n])
			}
		}
		k, err := rowKey(st, vs)
		if err != nil {
			return nil, err
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out, nil
}

// count evaluates a skip or limit.
func (x *executor) count(e lang.Expr) (int, error) {
	v, err := x.eval(e, nil)
	if err != nil {
		return 0, err
	}
	n, ok := v.(value.Int)
	if !ok || n < 0 {
		return 0, errAt(e, "type", "skip and limit need an int ≥ 0, not %s", v)
	}
	return int(min(int64(n), 1<<31)), nil
}

func (x *executor) show(st *lang.Show, rows []prow) ([]prow, []string, error) {
	names := make([]string, len(st.Items))
	for i, it := range st.Items {
		names[i] = it.Name
		if names[i] == "" {
			names[i] = lang.FormatExpr(it.Expr)
		}
	}
	out := make([]prow, len(rows))
	for i, r := range rows {
		vars := lang.Row{}
		for j, it := range st.Items {
			v, err := x.evalLazy(it.Expr, r.frame())
			if err != nil {
				return nil, nil, err
			}
			vars[names[j]] = v
		}
		out[i] = prow{vars: vars}
	}
	return out, names, nil
}

func (x *executor) bind(st *lang.Bind, rows []prow) error {
	if len(rows) != 1 {
		return errAt(st, "constraint", "bind needs exactly one row, and there are %d", len(rows))
	}
	v := rows[0].vars[st.Var]
	var id value.ID
	switch v := v.(type) {
	case value.Ref:
		id = v.Target
	case value.ID:
		id = v
	default:
		return errAt(st, "type", "bind saves an entity or relation, not %s", orNull(v).Code())
	}
	n, ok, err := x.tx.Exists(id)
	if err != nil {
		return fail(st, err)
	}
	if !ok {
		return errAt(st, "not_found", "%s no longer exists", st.Var)
	}
	h := Handle{ID: id, Node: n}
	switch n {
	case model.NodeEntity:
		if k, _, err := x.graph.kindOf(id); err == nil && k != nil {
			h.Kind = k.ID
		}
	case model.NodeRelation:
		if rel, err := x.tx.Relation(id); err == nil {
			h.Kind = rel.Type
		}
	}
	x.bindHandle(st.Handle, h)
	return nil
}

// dataStep runs a data change for every row. Only pop … as keeps rows.
func (x *executor) dataStep(st *lang.DataStep, rows []prow) ([]prow, int, bool, error) {
	total := 0
	for i, r := range rows {
		var n int
		var err error
		switch s := st.Stmt.(type) {
		case *lang.Create:
			_, err = x.create(s, r.vars)
			n = 1
		case *lang.Upsert:
			var res *Result
			if res, err = x.upsert(s, r.vars); err == nil {
				n = res.Affected
			}
		case *lang.Update:
			n, err = x.update(s, r.vars)
		case *lang.Delete:
			n, err = x.delete(s, r.vars)
		case *lang.PurgeHistory:
			n, err = x.purge(s, r.vars)
		case *lang.Relate:
			_, err = x.relate(s, r.vars)
			n = 1
		case *lang.Unrelate:
			n, err = x.unrelate(s, r.vars)
		case *lang.Push:
			n, err = x.push(s, r.vars)
		case *lang.Pop:
			var v value.Value
			if v, err = x.pop(s, r.vars); err == nil && s.As != "" {
				rows[i] = r.with(s.As, v)
			}
			n = 1
		}
		if err != nil {
			return nil, 0, false, err
		}
		total += n
	}
	if pop, ok := st.Stmt.(*lang.Pop); ok && pop.As != "" {
		return rows, total, false, nil
	}
	return nil, total, true, nil
}

// ===== Patterns =====

func (x *executor) follow(st *lang.Follow, rows []prow) ([]prow, error) {
	var out []prow
	for _, r := range rows {
		err := x.matchPattern(st, r, func(nr prow) error {
			out = append(out, nr)
			return x.bindRow(st, len(nr.vars))
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// matchPattern finds every way the pattern matches from row r, stopping
// at the first error emit returns.
func (x *executor) matchPattern(st *lang.Follow, r prow, emit func(prow) error) error {
	pt := st.Pattern
	if x.past != nil { // in an expression of an as of query
		return errAt(st, "unsupported", "relations have no history, so an as of query can't follow them")
	}
	for _, n := range x.info.OuterNodes[st] {
		v := x.ev.Outer[n]
		if value.IsNull(v) {
			return nil // nothing to match at
		}
		r = r.with(n, v)
	}
	starts, err := x.startNodes(pt.Nodes[0], r)
	if err != nil {
		return err
	}
	for _, s := range starts {
		path := []value.Value{x.pathNode(s.id)}
		if err := x.walk(st, 0, s.id, s.row, path, emit); err != nil {
			return err
		}
	}
	return nil
}

type start struct {
	id  value.ID
	row prow
}

// nodeOf returns the node a bound value names: the entity, or its field.
func (x *executor) nodeOf(n lang.Node, v value.Value, field string) (value.ID, bool, error) {
	var id value.ID
	switch v := v.(type) {
	case value.Ref:
		id = v.Target
	case value.ID:
		id = v
	default:
		return id, false, nil
	}
	if field == "" {
		return id, true, nil
	}
	e, ok, err := x.graph.entity(id)
	if err != nil || !ok {
		return id, false, fail(n, err)
	}
	f, ok := e.Field(field)
	if !ok {
		return id, false, nil
	}
	return f.ID, true, nil
}

// startNodes returns where a pattern starts: a bound variable, handle or
// ID, or (in match) every entity of the node's kind.
func (x *executor) startNodes(pn *lang.PNode, r prow) ([]start, error) {
	var v value.Value
	switch {
	case pn.Handle != "":
		v, _ = x.handleValue(pn.Handle)
	case pn.ID != nil:
		v = *pn.ID
	default:
		if bound, ok := r.vars[pn.Var]; ok {
			v = bound
			break
		}
		var out []start
		var hidden error
		err := x.tx.Entities(pn.Kind, func(id value.ID) bool {
			var ok bool
			if _, ok, hidden = x.graph.kindOf(id); hidden != nil {
				return false
			}
			if ok {
				out = append(out, start{id, r.with(pn.Var, value.Ref{Target: id})})
			}
			return true
		})
		if hidden != nil {
			return nil, fail(pn, hidden)
		}
		if err != nil || pn.Field == "" {
			return out, fail(pn, err)
		}
		var fields []start
		for _, s := range out {
			if fid, ok, err := x.nodeOf(pn, value.Ref{Target: s.id}, pn.Field); err != nil {
				return nil, err
			} else if ok {
				fields = append(fields, start{fid, s.row})
			}
		}
		return fields, nil
	}
	id, ok, err := x.nodeOf(pn, v, pn.Field)
	if err != nil || !ok {
		return nil, err
	}
	if owner, isRef := v.(value.Ref); isRef {
		if _, visible, err := x.graph.kindOf(owner.Target); err != nil || !visible {
			return nil, fail(pn, err)
		}
	}
	return []start{{id, r}}, nil
}

// pathNode is how a node appears in a path value: an entity as a ref,
// a field as its ID.
func (x *executor) pathNode(id value.ID) value.Value {
	if _, ok := x.graph.ents[id]; ok {
		return value.Ref{Target: id}
	}
	if n, ok, _ := x.tx.Exists(id); ok && n == model.NodeEntity {
		return value.Ref{Target: id}
	}
	return id
}

// walk matches edge i onwards from node cur.
func (x *executor) walk(st *lang.Follow, i int, cur value.ID, r prow, path []value.Value, emit func(prow) error) error {
	pt := st.Pattern
	if i == len(pt.Edges) {
		if st.PathVar != "" {
			p, err := value.NewList(path...)
			if err != nil {
				return fail(st, err)
			}
			r = r.with(st.PathVar, p)
		}
		return emit(r)
	}
	e, next := pt.Edges[i], pt.Nodes[i+1]
	props, err := x.edgeProps(e, r)
	if err != nil {
		return err
	}
	hops := x.hops
	if st.Shortest && e.HasDepth {
		hops = func(e *lang.Edge, cur value.ID, props map[string]value.Value, fn func(value.ID, []value.Value, value.ID) error) error {
			return x.reach(e, next, cur, props, r, st.PathVar != "", fn)
		}
	}
	return hops(e, cur, props, func(end value.ID, seg []value.Value, rel value.ID) error {
		nr, ok, err := x.nodeMatches(next, end, r)
		if err != nil || !ok {
			return err
		}
		if e.Var != "" {
			if old, bound := nr.vars[e.Var]; bound {
				if !value.Equal(old, rel) {
					return nil
				}
			} else {
				nr = nr.with(e.Var, rel)
			}
		}
		return x.walk(st, i+1, end, nr, append(slices.Clone(path), seg...), emit)
	})
}

// edgeProps evaluates an edge's property filter.
func (x *executor) edgeProps(e *lang.Edge, r prow) (map[string]value.Value, error) {
	if e.Props == nil {
		return nil, nil
	}
	out := map[string]value.Value{}
	for _, en := range e.Props.Entries {
		k, err := x.eval(en.Key, r.frame())
		if err != nil {
			return nil, err
		}
		v, err := x.eval(en.Value, r.frame())
		if err != nil {
			return nil, err
		}
		out[k.(value.Text).Go()] = v
	}
	return out, nil
}

// hops calls fn for every node reachable from cur along e, with the path
// segment walked (alternating relation IDs and nodes) and, for a single
// hop, the relation. Multi-hop walks never visit an entity twice.
func (x *executor) hops(e *lang.Edge, cur value.ID, props map[string]value.Value, fn func(end value.ID, seg []value.Value, rel value.ID) error) error {
	lo, hi := 1, 1
	if e.HasDepth {
		lo, hi = e.Min, e.Max
		if hi < 0 {
			hi = x.ctx.Settings.MaxDepth
		}
	}
	visited := map[value.ID]bool{cur: true}
	var step func(node value.ID, depth int, seg []value.Value, last value.ID) error
	step = func(node value.ID, depth int, seg []value.Value, last value.ID) error {
		if depth >= lo {
			if err := fn(node, seg, last); err != nil {
				return err
			}
		}
		if depth == hi {
			return nil
		}
		rels, err := x.edgeRelations(e, node, props != nil || e.Var != "")
		if err != nil {
			return err
		}
		for _, rel := range rels {
			if err := x.tick(e); err != nil {
				return err
			}
			if !propsMatch(rel, props) {
				continue
			}
			if e.Var != "" {
				x.graph.keepRelation(rel) // later steps read its properties
			}
			other := otherEnd(e, rel, node)
			if visited[other] {
				continue
			}
			visited[other] = true
			err := step(other, depth+1, append(slices.Clone(seg), rel.ID, x.pathNode(other)), rel.ID)
			delete(visited, other)
			if err != nil {
				return err
			}
		}
		return nil
	}
	return step(cur, 0, nil, value.ID{})
}

// visitBytes estimates what reach holds for a node it visited.
const visitBytes = 96

// reach is hops for a shortest step: it calls fn once for every node
// reachable from cur along e, nearest first, with a shortest path to it
// when wantPath. A step without a maximum depth goes as far as the graph
// does, since each node is visited once. When next is a node already
// known, the search ends at it.
func (x *executor) reach(e *lang.Edge, next *lang.PNode, cur value.ID, props map[string]value.Value, r prow, wantPath bool,
	fn func(end value.ID, seg []value.Value, rel value.ID) error) error {
	want, known, err := x.knownNode(next, r)
	if err != nil || known && want == nil {
		return err
	}
	type from struct{ node, rel value.ID }
	visited := map[value.ID]from{cur: {}}
	var reserved int64
	defer func() { x.budget.Release(reserved) }()
	seg := func(depth int, n value.ID) []value.Value {
		if !wantPath {
			return nil
		}
		out := make([]value.Value, 2*depth)
		for i := len(out) - 2; i >= 0; i -= 2 {
			f := visited[n]
			out[i], out[i+1] = f.rel, x.pathNode(n)
			n = f.node
		}
		return out
	}
	level := []value.ID{cur}
	for depth := 1; len(level) > 0 && (e.Max < 0 || depth <= e.Max); depth++ {
		var found []value.ID
		for _, node := range level {
			rels, err := x.edgeRelations(e, node, props != nil)
			if err != nil {
				return err
			}
			for _, rel := range rels {
				if err := x.tick(e); err != nil {
					return err
				}
				if !propsMatch(rel, props) {
					continue
				}
				other := otherEnd(e, rel, node)
				if _, seen := visited[other]; seen {
					continue
				}
				if len(visited)%1024 == 0 {
					if err := x.budget.Reserve(1024 * visitBytes); err != nil {
						return errAt(e, "limit", "%v", err)
					}
					reserved += 1024 * visitBytes
				}
				visited[other] = from{node, rel.ID}
				found = append(found, other)
				if depth < e.Min || want != nil && *want != other {
					continue
				}
				if err := fn(other, seg(depth, other), rel.ID); err != nil || want != nil {
					return err
				}
			}
		}
		level = found
	}
	return nil
}

// knownNode returns the node a pattern node stands for when it is bound
// already: known, with a nil ID when it stands for nothing.
func (x *executor) knownNode(pn *lang.PNode, r prow) (*value.ID, bool, error) {
	v, known := r.vars[pn.Var]
	switch {
	case pn.Handle != "":
		v, known = x.handleValue(pn.Handle)
	case pn.ID != nil:
		v, known = *pn.ID, true
	}
	if !known {
		return nil, false, nil
	}
	id, ok, err := x.nodeOf(pn, v, pn.Field)
	if err != nil || !ok {
		return nil, true, err
	}
	return &id, true, nil
}

// otherEnd returns the end of rel that e leads to from node.
func otherEnd(e *lang.Edge, rel *model.Relation, node value.ID) value.ID {
	if e.Dir == lang.DirIn || e.Dir == lang.DirEither && rel.To == node {
		return rel.From
	}
	return rel.To
}

// edgeRelations lists the relations of an edge's types touching node in
// the edge's direction, with their properties only when withProps (the
// edge filters on them or binds the relation for later steps).
func (x *executor) edgeRelations(e *lang.Edge, node value.ID, withProps bool) ([]*model.Relation, error) {
	dir := engine.Out
	switch e.Dir {
	case lang.DirIn:
		dir = engine.In
	case lang.DirEither:
		dir = engine.Both
	}
	types := e.Types
	if e.AnyType {
		types = []string{""}
	}
	var out []*model.Relation
	for _, t := range types {
		list := x.tx.Edges
		if withProps {
			list = x.tx.Relations
		}
		rels, err := list(node, dir, t)
		if err != nil {
			return nil, fail(e, err)
		}
		out = append(out, rels...)
	}
	return out, nil
}

func propsMatch(rel *model.Relation, props map[string]value.Value) bool {
	for k, want := range props {
		got, ok := rel.Props.Get(value.MustText(k))
		if !ok {
			got = value.Null
		}
		if !value.Equal(got, want) {
			return false
		}
	}
	return true
}

// nodeEnd is what a pattern node that stands for an entity was reached at.
type nodeEnd struct {
	node    *lang.PNode
	matched bool   // at an entity it matches
	field   string // at a field: the first one's name
}

func (x *executor) nodeEnd(pn *lang.PNode) *nodeEnd {
	for _, e := range x.ends { // a pattern has few nodes
		if e.node == pn {
			return e
		}
	}
	e := &nodeEnd{node: pn}
	x.ends = append(x.ends, e)
	return e
}

// noteFieldEnd records that pattern node pn, which stands for an entity,
// was reached at id, if id is a field of an entity that pn would match
// and the user may see.
func (x *executor) noteFieldEnd(pn *lang.PNode, id value.ID) error {
	e := x.nodeEnd(pn)
	if e.matched || e.field != "" {
		return nil // no warning, or one already
	}
	nk, ok, err := x.tx.Exists(id)
	if err != nil || !ok || nk != model.NodeField {
		return err
	}
	f, err := x.tx.FieldByID(id)
	if err != nil {
		return err
	}
	k, ok, err := x.graph.kindOf(f.Entity)
	if err != nil || !ok || pn.Kind != "" && (k == nil || k.Name != pn.Kind) {
		return err
	}
	e.field = f.Name
	return nil
}

// endWarnings warns about pattern nodes that reached only fields: they
// match nothing, which is easily taken for missing data.
func (x *executor) endWarnings() []*lang.Error {
	var out []*lang.Error
	for _, e := range x.ends {
		if e.field == "" || e.matched {
			continue
		}
		out = append(out, &lang.Error{Pos: e.node.Position(), Code: "warning", Msg: "relations lead to the field " + e.field +
			" here, not to an entity, so " + e.node.Var + " matches nothing; to reach the field, write " + e.node.Var + "." + e.field})
	}
	return out
}

// nodeMatches checks that the node reached is one pattern node pn
// accepts, binding pn's variable if it is new.
func (x *executor) nodeMatches(pn *lang.PNode, id value.ID, r prow) (prow, bool, error) {
	var want value.Value
	switch {
	case pn.Handle != "":
		want, _ = x.handleValue(pn.Handle)
	case pn.ID != nil:
		want = *pn.ID
	default:
		if bound, ok := r.vars[pn.Var]; ok {
			want = bound
		}
	}
	if want != nil {
		wid, ok, err := x.nodeOf(pn, want, pn.Field)
		return r, ok && wid == id, err
	}
	owner := id
	if pn.Field != "" {
		f, err := x.tx.FieldByID(id)
		if err != nil || f.Name != pn.Field {
			return r, false, nil // not a field, or another field
		}
		owner = f.Entity
	}
	k, ok, err := x.graph.kindOf(owner)
	if err == nil && !ok && pn.Field == "" {
		err = x.noteFieldEnd(pn, id)
	}
	if err != nil || !ok {
		return r, false, fail(pn, err)
	}
	if pn.Kind != "" && (k == nil || k.Name != pn.Kind) {
		return r, false, nil
	}
	if pn.Field == "" {
		x.nodeEnd(pn).matched = true
	}
	return r.with(pn.Var, value.Ref{Target: owner}), true, nil
}
