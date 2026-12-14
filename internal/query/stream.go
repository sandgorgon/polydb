package query

import (
	"errors"

	"github.com/sandgorgon/polydb/internal/lang"
)

// Streaming up to a limit (spec/rhizome.md §8.1): when a limit comes
// before any step that needs all its rows (sort, group by, distinct,
// union, bind, a data step or an aggregate), the steps before it run one
// row at a time, and the source and every follow stop once the limit is
// met. A query like find … | where search(…) | limit 50 then reads 50
// matches, not all of them. Rows come in the same order as when every
// step runs to the end, so the result is the same.

// errEnough stops a source or a follow once a limit has its rows.
var errEnough = errors.New("query: limit reached")

// streamUntil returns the index of the limit step that the steps from
// first on can stream up to, or false if there is none.
func (x *executor) streamUntil(pl *lang.Pipeline, first int) (int, bool) {
	if x.ctx.NoStream {
		return 0, false
	}
	for i := first; i < len(pl.Steps); i++ {
		st := pl.Steps[i]
		if x.info.Grouped[st] {
			return 0, false
		}
		switch st.(type) {
		case *lang.Where, *lang.Follow, *lang.Let, *lang.Show, *lang.Skip:
		case *lang.Limit:
			return i, true
		default:
			return 0, false
		}
	}
	return 0, false
}

// stream runs steps first through the limit step last, one row at a time,
// on the rows run produces. It returns the rows the limit keeps, the
// column names after the limit, and how many rows each step passed on,
// counting the source as step first-1.
func (x *executor) stream(pl *lang.Pipeline, run func(func(prow) error) error, names []string,
	first, last int) ([]prow, []string, []int, error) {
	for _, st := range pl.Steps[first:last] {
		switch st := st.(type) {
		case *lang.Follow:
			names = appendNew(names, x.patternNames(st)...)
		case *lang.Let:
			names = appendNew(names, st.Name)
		case *lang.Show:
			names = make([]string, len(st.Items))
			for j, it := range st.Items {
				names[j] = it.Name
				if names[j] == "" {
					names[j] = lang.FormatExpr(it.Expr)
				}
			}
		}
	}
	limit, err := x.count(pl.Steps[last].(*lang.Limit).N)
	if err != nil {
		return nil, nil, nil, err
	}
	var out []prow
	if limit == 0 {
		return out, names, make([]int, last-first+2), nil
	}
	var passed []int
	err = x.relayTo(func() (err error) {
		passed, err = x.streamTo(pl.Steps[first:last], run, func(r prow) error {
			out = append(out, r)
			if len(out) == limit {
				return errEnough
			}
			if len(out)%boundCheckEvery != 0 {
				return nil
			}
			if err := x.budget.Hold(rowsBytes(len(out), len(r.vars))); err != nil {
				return errAt(pl.Steps[last], "limit", "%v", err)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return out, names, append(passed, len(out)), nil
}

// streamTo runs steps one row at a time on the rows run produces, passing
// what comes out to sink, which may stop with errEnough. It returns how
// many rows the source and then each step passed on.
func (x *executor) streamTo(steps []lang.Step, run func(func(prow) error) error, sink func(prow) error) ([]int, error) {
	passed := make([]int, len(steps)+1) // [0] is the source
	skip := make([]int, len(steps))
	for i, st := range steps {
		if s, ok := st.(*lang.Skip); ok {
			var err error
			if skip[i], err = x.count(s.N); err != nil {
				return nil, err
			}
		}
	}
	var push func(i int, r prow) error
	push = func(i int, r prow) error {
		passed[i]++ // r reached step i
		if i == len(steps) {
			return sink(r)
		}
		switch st := steps[i].(type) {
		case *lang.Where:
			if err := x.tick(st.Cond); err != nil {
				return err
			}
			ok, err := x.ev.Cond(st.Cond, r.frame())
			if err != nil {
				return fail(st.Cond, err)
			}
			if !ok {
				return nil
			}
		case *lang.Let:
			v, err := x.eval(st.Value, r.frame())
			if err != nil {
				return err
			}
			r = r.with(st.Name, v)
		case *lang.Show:
			shown, _, err := x.show(st, []prow{r})
			if err != nil {
				return err
			}
			r = shown[0]
		case *lang.Skip:
			if skip[i] > 0 {
				skip[i]--
				return nil
			}
		case *lang.Follow:
			return x.matchPattern(st, r, func(nr prow) error {
				if err := x.bindRow(st, len(nr.vars)); err != nil {
					return err
				}
				return push(i+1, nr)
			})
		}
		return push(i+1, r)
	}
	if err := run(func(r prow) error { return push(0, r) }); err != nil && err != errEnough {
		return nil, err
	}
	// passed[i] is what reached step i: what the source or step i-1 passed on.
	return passed, nil
}
