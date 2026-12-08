package query

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
)

// The ranked top-N gives the rows that scoring every match and sorting
// them all gives (the planner off), with ties, extra conditions, more
// sort keys and skips.
func TestRankMatchesFullSort(t *testing.T) {
	n := 400
	s := planData(t, n, 13)
	rng := rand.New(rand.NewPCG(21, 22))
	pick := func(xs ...string) string { return xs[rng.IntN(len(xs))] }
	ranked, matched := 0, 0
	for range 300 {
		q := pick("alpha", "beta", "alpha OR gamma", "al*", "\\\"beta delta\\\"", "gamma -ray", "epsilon OR delta OR ray", "nothing")
		src := fmt.Sprintf(`find Person p | where search(p.bio, "%s")`, q)
		if rng.IntN(3) == 0 {
			src += pick(" and p.age > 20", " | where p.city = \"Oslo\"", " and p.age / 0 > 1")
		}
		src += fmt.Sprintf(` | sort score(p.bio, "%s") desc`, q) + pick("", ", p.email", ", p.name desc")
		src += pick("", fmt.Sprintf(" | skip %d", rng.IntN(5))) + fmt.Sprintf(" | limit %d", rng.IntN(12))
		src += fmt.Sprintf(` | show p.email, score(p.bio, "%s")`, q)
		if strings.Contains(s.planOf(src), "best") {
			ranked++
		}
		st, err := lang.ParseStatement(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		run := func(noPlanner bool) (string, error) {
			tx := s.db.Begin(engine.TxOptions{User: "tester"})
			defer tx.Rollback()
			res, err := Exec(&Context{Tx: tx, NoPlanner: noPlanner}, st)
			if err != nil {
				return "", err
			}
			return render(res), nil
		}
		want, werr := run(true)
		got, gerr := run(false)
		switch {
		case werr != nil:
			// the planner may skip rows that raise the error
		case gerr != nil:
			t.Errorf("%s:\n ranked: %v\n full gives %s", src, gerr, want)
		case got != want:
			t.Errorf("%s:\n ranked %s\n   full %s", src, got, want)
		default:
			matched++
		}
	}
	t.Logf("%d matched, %d ranked from the index", matched, ranked)
	if matched < 250 || ranked < 200 {
		t.Errorf("too few cases exercised: %d matched, %d ranked", matched, ranked)
	}
}

// A ranked top-N binds only the rows it keeps.
func TestRankBindsFew(t *testing.T) {
	s := planData(t, 1000, 14)
	for _, c := range []struct {
		q        string
		maxBound int
	}{
		{`find Person p | where search(p.bio, "alpha") | sort score(p.bio, "alpha") desc | limit 5 | show p.email`, 5},
		{`find Person p | where search(p.bio, "alpha OR beta") | sort score(p.bio, "alpha OR beta") desc | skip 3 | limit 4 | show p.email`, 7},
	} {
		st, err := lang.ParseStatement(c.q)
		if err != nil {
			t.Fatal(err)
		}
		tx := s.db.Begin(engine.TxOptions{User: "tester"})
		var sp *SourcePlan
		res, err := Exec(&Context{Tx: tx, Planned: func(p *SourcePlan) { sp = p }}, st)
		tx.Rollback()
		if err != nil {
			t.Fatalf("%s: %v", c.q, err)
		}
		if sp == nil || len(sp.Vars) != 1 || !strings.Contains(sp.Top, "rank the matches by score") {
			t.Fatalf("%s: not ranked: %+v", c.q, sp)
		}
		if b := sp.Vars[0].Rows; b > c.maxBound || len(res.Rows) == 0 {
			t.Errorf("%s: bound %d entities for %d rows (at most %d wanted)", c.q, b, len(res.Rows), c.maxBound)
		}
	}
}
