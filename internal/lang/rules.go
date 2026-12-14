package lang

import (
	"slices"

	"github.com/sandgorgon/polydb/value"
)

// Inference rules (spec/rhizome.md §5.5).

// CheckRule checks a rule's query before a run, with the values of its
// parameters known.
func CheckRule(env *Env, pl *Pipeline) (*Info, error) {
	c := newChecker(env)
	err := c.ruleQuery(pl)
	return c.info, err
}

// ruleQuery checks a rule's query. It can't use handles, which belong to
// a session.
func (c *checker) ruleQuery(pl *Pipeline) error {
	env := *c.env
	env.Handles, env.LookupHandle, env.HandleNames = nil, nil, nil
	c.env, c.rule = &env, true
	if _, err := c.pipeline(pl); err != nil {
		return err
	}
	slices.Sort(c.info.Reads)
	return nil
}

// reads notes relation types a rule's query reads.
func (c *checker) reads(types ...string) {
	for _, t := range types {
		if !slices.Contains(c.info.Reads, t) {
			c.info.Reads = append(c.info.Reads, t)
		}
	}
}

// readsDegree notes the type degree() counts.
func (c *checker) readsDegree(call *Call) error {
	if !c.rule {
		return nil
	}
	if len(call.Args) > 1 {
		if l, ok := call.Args[1].(*Lit); ok {
			if t, ok := l.Val.(value.Text); ok {
				c.reads(t.Go())
				return nil
			}
		}
	}
	return errAt(call.P, "syntax", "in a rule, degree needs the relation type as a text, such as degree(p, \"knows\")")
}

func (c *checker) hasRule(at Pos, name string) error {
	cat, err := c.cat()
	if err != nil {
		return err
	}
	if _, ok := cat.Rule(name); ok {
		return nil
	}
	var names []string
	for _, r := range cat.Rules() {
		names = append(names, r.Name)
	}
	return errAt(at, "not_found", "no rule %s%s", name, didYouMean(name, names))
}
