package engine

import (
	"bytes"
	"time"

	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/value"
)

// Inference rules (spec/rhizome.md §5.5). A rule's relations are ordinary
// ones that carry its ID, so queries read them like any other, and each
// run replaces exactly those: relations made by hand, or by another rule,
// are left alone even when they have the same type.

// DefineRule defines a rule, or with replace changes one. Its relations
// change when it next runs.
func (tx *Tx) DefineRule(r model.Rule, replace bool) (value.ID, error) {
	if old, ok := tx.Catalog().Rule(r.Name); replace {
		if !ok {
			return value.ID{}, errorf(CodeNotFound, "no rule %s", r.Name)
		}
		if old.Infers != r.Infers {
			return value.ID{}, errorf(CodeConstraint, "rule %s infers %s relations, not %s; drop it, or define another", r.Name, old.Infers, r.Infers)
		}
	}
	e, err := tx.editing()
	if err != nil {
		return value.ID{}, err
	}
	id, err := e.DefineRule(r, replace)
	return id, wrap(CodeConstraint, err)
}

// DropRule removes a rule and the relations it inferred, and returns how
// many there were.
func (tx *Tx) DropRule(name string) (int, error) {
	r, ok := tx.Catalog().Rule(name)
	if !ok {
		return 0, errorf(CodeNotFound, "no rule %s", name)
	}
	rels, err := tx.inferredBy(r)
	if err != nil {
		return 0, err
	}
	for _, rel := range rels {
		tx.deleteRelation(rel)
	}
	tx.t.Delete(ruleRunKey(r.ID))
	e, err := tx.editing()
	if err != nil {
		return 0, err
	}
	return len(rels), wrap(CodeConstraint, e.DropRule(name))
}

// inferredBy returns the relations a rule inferred.
func (tx *Tx) inferredBy(r *model.Rule) ([]*model.Relation, error) {
	rt, ok := tx.Catalog().RelationType(r.Infers)
	if !ok {
		return nil, nil
	}
	var out []*model.Relation
	err := tx.scan(keys.OfType(rt.ID), false, func(k, _ []byte) error {
		rel, err := tx.Relation(value.ID(k[len(k)-len(value.ID{}):]))
		if err == nil && rel.Rule == r.ID {
			out = append(out, rel)
		}
		return err
	})
	return out, err
}

// Inferred is a relation a rule's query gives.
type Inferred struct {
	From, To value.ID
	Props    Fields
}

// RuleRun is what a run of a rule did.
type RuleRun struct {
	At                              time.Time
	Added, Changed, Removed, Stayed int
}

// Total is how many relations the rule has after the run.
func (r RuleRun) Total() int { return r.Added + r.Changed + r.Stayed }

// ReplaceInferred makes a rule's relations those given, writing only what
// differs from the ones it has.
func (tx *Tx) ReplaceInferred(r *model.Rule, rels []Inferred) (RuleRun, error) {
	run := RuleRun{At: tx.Now()}
	if err := tx.writable(); err != nil {
		return run, err
	}
	rt, err := tx.ensureRelationType(r.Infers)
	if err != nil {
		return run, err
	}
	// Equal values of different types (1 and 1.0) are a change.
	same := func(a, b value.Map) bool { return bytes.Equal(value.Encode(a), value.Encode(b)) }
	type ends struct{ from, to value.ID }
	want := make(map[ends]value.Map, len(rels))
	for _, in := range rels {
		pm, err := tx.relationProps(rt, in.Props)
		if err != nil {
			return run, err
		}
		e := ends{in.From, in.To}
		if have, ok := want[e]; ok && !same(have, pm) {
			return run, errorf(CodeConstraint, "rule %s gives two %s relations from %s to %s with different properties; group by both ends to make one", r.Name, r.Infers, in.From, in.To)
		}
		want[e] = pm
	}
	have, err := tx.inferredBy(r)
	if err != nil {
		return run, err
	}
	// Removals come first, so that a limit on relations per node counts
	// what stays.
	kept := map[ends]bool{}
	for _, rel := range have {
		e := ends{rel.From, rel.To}
		pm, ok := want[e]
		switch {
		case !ok || kept[e]:
			tx.deleteRelation(rel)
			run.Removed++
			continue
		case same(rel.Props, pm):
			run.Stayed++
		default:
			rel.Props = pm
			tx.t.Set(keys.Relation(rel.ID), keys.EncodeRelation(rel))
			run.Changed++
		}
		kept[e] = true
	}
	for _, in := range rels {
		e := ends{in.From, in.To}
		if kept[e] {
			continue
		}
		kept[e] = true
		if _, err := tx.relate(tx.newID(), in.From, r.Infers, in.To, in.Props, r.ID); err != nil {
			return run, err
		}
		run.Added++
	}
	at, err := value.NewTime(run.At)
	if err != nil {
		return run, wrap(CodeInternal, err)
	}
	rec, err := value.NewList(at, value.Int(int64(run.Total())))
	if err != nil {
		return run, wrap(CodeInternal, err)
	}
	// Every run writes this, so two at once conflict rather than both add.
	tx.t.Set(ruleRunKey(r.ID), value.Encode(rec))
	return run, nil
}

func ruleRunKey(id value.ID) []byte { return keys.Meta("rule/" + id.String()) }

// LastRun returns when a rule last ran and how many relations it had
// then; ok is false if it hasn't run.
func (tx *Tx) LastRun(r *model.Rule) (at value.Value, n value.Value, ok bool, err error) {
	b, ok, err := tx.get(ruleRunKey(r.ID))
	if err != nil || !ok {
		return nil, nil, false, err
	}
	v, err := value.Decode(b)
	if l, isList := v.(value.List); err == nil && isList && l.Len() == 2 {
		return l.At(0), l.At(1), true, nil
	}
	return nil, nil, false, errorf(CodeInternal, "rule %s: unreadable run record (%v)", r.Name, err)
}
