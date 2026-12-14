package query

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sandgorgon/polydb/internal/lang"
)

// Aggregates worked out as rows pass give what aggregating each group's
// collected rows gives, errors included.
func TestAggregatesMatchFullRun(t *testing.T) {
	s := streamData(t, 200)
	rng := rand.New(rand.NewPCG(21, 22))
	pick := func(xs ...string) string { return xs[rng.IntN(len(xs))] }
	agg := func() string {
		return pick("count()", "count(p.age)", "sum(p.age)", "avg(p.age)", "min(p.city)", "max(p.age)", "max(p.email)",
			"collect(p.age)", "collect_set(p.city)", "sum(p.age) / count()", "sum(p.misc)", "min(p.misc)", "sum(p.age / (p.age - 20))",
			"coalesce(max(p.age), 0) + min(p.age)", "sum(if(p.age > 30, 1, 0))")
	}
	matched, failed := 0, 0
	for range 600 {
		q := "find Person p"
		follows := false
		for range rng.IntN(3) {
			switch rng.IntN(4) {
			case 0:
				q += fmt.Sprintf(" | where p.age > %d", rng.IntN(60))
			case 1:
				q += fmt.Sprintf(" | skip %d", rng.IntN(30))
			case 2:
				if !follows {
					q += " | follow p ~knows r~> Person f"
					follows = true
				}
			case 3:
				q += pick(" | sort p.email", " | distinct p.age", " | limit 50") // these need rows first
			}
		}
		aggs := []string{agg(), agg()}
		if follows {
			aggs = append(aggs, pick("sum(r.since)", "count(r.since)", "max(f.age)"))
		}
		switch rng.IntN(4) {
		case 0:
			q += " | let a = " + aggs[0] + pick(" | show a", " | where a is not null | show a, a as b")
		case 1:
			q += " | show " + aggs[0] + " as a, " + aggs[len(aggs)-1] + " as b"
		default:
			q += " | group by " + pick("p.city as g", "p.age as g", "p.age % 5 as g", "p.city as g, p.age % 2 as h", "p.misc as g")
			if rng.IntN(2) == 0 {
				q += " | having " + pick("count() > 2", "max(p.age) > 30", "g is not null")
			}
			if rng.IntN(2) == 0 {
				q += " | sort " + aggs[0] + pick("", " desc")
			}
			q += " | show g, " + aggs[0] + " as a, " + aggs[len(aggs)-1] + " as b"
			q += pick("", " | sort a", " | limit 3", " | where b is not null", " | show count()")
		}
		st, err := lang.ParseStatement(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for _, noPlanner := range []bool{false, true} {
			want, _, werr := runWith(s, st, true, noPlanner)
			got, _, gerr := runWith(s, st, false, noPlanner)
			switch {
			case (werr == nil) != (gerr == nil):
				t.Errorf("%s (planner %v):\n as rows pass: %v\n collected: %v", q, !noPlanner, gerr, werr)
			case werr != nil:
				failed++
				if strings.Contains(gerr.Error(), "internal") {
					t.Errorf("%s: %v", q, gerr)
				}
			case got != want:
				t.Errorf("%s (planner %v):\n as rows pass %s\n    collected %s", q, !noPlanner, got, want)
			default:
				matched++
			}
		}
	}
	t.Logf("%d matched, %d failed both ways", matched, failed)
	if matched < 500 || failed < 20 {
		t.Errorf("too few cases exercised: %d matched, %d failed", matched, failed)
	}
}
