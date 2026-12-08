package query

import (
	"bytes"
	"cmp"
	"slices"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/fulltext"
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/value"
)

// rankN is the ranked top-N (spec/rhizome.md §7.5): for
//
//	find D d | where search(d.f, q) … | sort score(d.f, q) desc … | [skip m] limit n
//
// the text index scores every match from its entries alone, and only the
// best are bound, best first, until n of them pass the conditions (and
// any that tie with the last). The sort step then orders them as it
// would have ordered all the matches.
type rankN struct {
	n int // skip plus limit
	// ties: the sort has more keys, so rows tying with the n-th on score
	// may come before it. With score alone, ties keep ID order, which
	// ranking by (score, ID) already gives.
	ties bool
}

// rankN plans a ranked top-N when the single variable is found through
// a text index and the steps after the source sort by score() of the same
// field and query, descending, then keep a limited number of rows.
func (pc *planner) rankN(p *plan) error {
	x, lv := pc.x, p.levels[0]
	if lv.path.how != pathText || lv.kind == nil || x.ctx.NoRank {
		return nil
	}
	steps := pc.pl.Steps[p.consumed:]
	if len(steps) < 2 {
		return nil
	}
	srt, ok := steps[0].(*lang.Sort)
	if !ok || x.info.Grouped[srt] || !srt.Keys[0].Desc {
		return nil
	}
	call, ok := srt.Keys[0].Expr.(*lang.Call)
	if !ok || call.Name != "score" || len(call.Args) != 2 {
		return nil
	}
	fe, ok := call.Args[0].(*lang.FieldExpr)
	if !ok || fe.Name != lv.path.field || !pc.isVar(fe.X, lv.kv.Var) ||
		lang.FormatExpr(call.Args[1]) != lang.FormatExpr(lv.path.val) {
		return nil
	}
	// score() reads the first text index on the field: rank with that one.
	if ix, err := scoredIndex(x.tx, lv.kind, fe.Name); err != nil || ix.ID != lv.path.text.ID {
		return nil
	}
	n := 0
	steps = steps[1:]
	if sk, ok := steps[0].(*lang.Skip); ok {
		m, err := x.count(sk.N)
		if err != nil {
			return nil
		}
		n, steps = m, steps[1:]
	}
	if len(steps) == 0 {
		return nil
	}
	lim, ok := steps[0].(*lang.Limit)
	if !ok {
		return nil
	}
	m, err := x.count(lim.N)
	if err != nil {
		return nil
	}
	p.rank = &rankN{n: n + m, ties: len(srt.Keys) > 1}
	return nil
}

// runRank binds the best-scoring matches until it has the rows the limit
// keeps: n rows that passed every early condition, and the rest of the
// rows that tie with the last of them. done is false when the query
// can't be read before the rows are bound, and the level runs as usual.
func (x *executor) runRank(pl *lang.Pipeline, p *plan) (out []srow, done bool, err error) {
	r, lv := p.rank, p.levels[0]
	if r.n == 0 {
		return nil, true, nil
	}
	qv, err := x.ev.Eval(lv.path.val, &lang.Frame{Row: lang.Row{}})
	if err != nil {
		return nil, false, nil
	}
	qt, ok := qv.(value.Text)
	if !ok {
		return nil, false, nil
	}
	q, err := fulltext.Parse(qt.Go())
	if err != nil {
		return nil, false, nil
	}
	ix, field := lv.path.text, lv.path.field
	corpus, err := x.graph.corpus(ix, field)
	if err != nil {
		return nil, false, fail(pl, err)
	}
	var m *engine.TextMatches
	if lv.path.fixed && lv.path.query == qt.Go() {
		m = lv.path.matches // planning already asked the index
	}
	ranked, sc, err := x.tx.TextRank(ix, field, q, corpus, m)
	if err != nil {
		return nil, false, fail(pl, err)
	}
	x.graph.keepScorer(ix, field, qt.Go(), sc) // score() on these rows agrees
	slices.SortFunc(ranked, func(a, b engine.Ranked) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})
	lv.skip = []lang.Expr{lv.path.cond} // the index answered search()
	clean, last, stopped := 0, 0.0, false
	for _, rk := range ranked {
		if stopped && rk.Score != last {
			break
		}
		row, keep, err := x.bindLevel(pl, lv, srow{vars: lang.Row{}, ids: make([]value.ID, 1)}, rk.ID)
		if err != nil {
			return nil, false, err
		}
		if !keep {
			continue
		}
		out = append(out, row)
		if !row.dirty && !stopped {
			if clean++; clean == r.n {
				if !r.ties {
					break
				}
				last, stopped = rk.Score, true
			}
		}
	}
	return out, true, nil
}
