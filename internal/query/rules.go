package query

import (
	"errors"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/value"
)

// Running inference rules (spec/rhizome.md §5.5): a rule's query runs as
// any other, its infer step collects the relations its rows give, and the
// engine makes the rule's relations those.

// inferredBytes estimates what one collected relation takes in memory,
// besides its properties.
const inferredBytes = 160

// infer collects the relation each row gives.
func (x *executor) infer(st *lang.Infer, rows []prow) error {
	s := st.Relate
	for _, r := range rows {
		if err := x.tick(st); err != nil {
			return err
		}
		from, err := x.node(s.From, r.vars)
		if err != nil {
			return err
		}
		to, err := x.node(s.To, r.vars)
		if err != nil {
			return err
		}
		if s.Edge.Dir == lang.DirIn {
			from, to = to, from
		}
		props, err := x.newProps(s.Edge, r.frame())
		if err != nil {
			return err
		}
		size := int64(inferredBytes)
		for k, v := range props {
			size += int64(len(k)) + valueSize(v)
		}
		if err := x.budget.Reserve(size); err != nil {
			return errAt(st, "limit", "%v", err)
		}
		x.inferred = append(x.inferred, engine.Inferred{From: from, To: to, Props: props})
	}
	return nil
}

// runRules runs one rule, or all of them in an order in which each reads
// what the ones before it inferred.
func (x *executor) runRules(s *lang.RunRules) (*Result, error) {
	cat := x.tx.Catalog()
	rules := cat.Rules()
	if s.Name != "" {
		r, _ := cat.Rule(s.Name)
		rules = []*model.Rule{r}
	}
	col := func(n string, t *value.Type) Column { return Column{n, lang.Static{Type: t}} }
	res := &Result{Columns: []Column{col("rule", value.TypeText), col("infers", value.TypeText), col("relations", value.TypeInt),
		col("added", value.TypeInt), col("changed", value.TypeInt), col("removed", value.TypeInt), col("time", value.TypeDuration)}}
	for _, r := range rules {
		began := time.Now()
		run, err := x.runRule(r)
		if err != nil {
			var le *lang.Error
			if errors.As(fail(s, err), &le) {
				return nil, errAt(s, le.Code, "rule %s: %s", r.Name, le.Msg)
			}
			return nil, err
		}
		n := func(i int) value.Value { return value.Int(int64(i)) }
		res.Rows = append(res.Rows, []any{value.MustText(r.Name), value.MustText(r.Infers), n(run.Total()), n(run.Added),
			n(run.Changed), n(run.Removed), value.Duration(time.Since(began))})
		res.Affected += run.Added + run.Changed + run.Removed
	}
	x.graph.reset()
	return res, nil
}

func (x *executor) runRule(r *model.Rule) (engine.RuleRun, error) {
	st, err := lang.ParseStatement(r.Query)
	if err != nil {
		return engine.RuleRun{}, err
	}
	pl, ok := st.(*lang.Pipeline)
	if !ok {
		return engine.RuleRun{}, &engine.Error{Code: engine.CodeInternal, Msg: "its stored text isn't a query"}
	}
	ctx := *x.ctx
	ctx.Handles, ctx.Outer, ctx.Trace, ctx.Planned = map[string]Handle{}, nil, nil, nil
	info, err := lang.CheckRule(ctx.env(), pl)
	if err != nil {
		return engine.RuleRun{}, err
	}
	rx := newExecutor(&ctx, info)
	if _, _, _, _, err := rx.pipeline(pl); err != nil {
		return engine.RuleRun{}, err
	}
	return x.tx.ReplaceInferred(r, rx.inferred)
}
