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
	steps := pl.Steps[first : last+1]
	passed := make([]int, len(steps)+1) // [0] is the source
	skip := make([]int, len(steps))
	for i, st := range steps {
		switch st := st.(type) {
		case *lang.Follow:
			names = appendNew(names, patternNames(st)...)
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
		case *lang.Skip, *lang.Limit:
			var n lang.Expr
			if s, ok := st.(*lang.Skip); ok {
				n = s.N
			} else {
				n = st.(*lang.Limit).N
			}
			c, err := x.count(n)
			if err != nil {
				return nil, nil, nil, err
			}
			skip[i] = c
		}
	}
	limit := skip[len(steps)-1]
	var out []prow
	if limit == 0 {
		return out, names, passed, nil
	}
	var push func(i int, r prow) error
	push = func(i int, r prow) error {
		passed[i]++ // r reached step i
		if i == len(steps)-1 {
			out = append(out, r)
			passed[i+1]++
			if len(out) == limit {
				return errEnough
			}
			return nil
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
	err := run(func(r prow) error { return push(0, r) })
	if err != nil && err != errEnough {
		return nil, nil, nil, err
	}
	// passed[i] is what reached step i: what the source or step i-1 passed on.
	return out, names, passed, nil
}
