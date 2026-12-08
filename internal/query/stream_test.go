package query

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
)

// streamData is the planner's test data with a relation to follow.
func streamData(t *testing.T, n int) *session {
	s := planData(t, n, 11)
	s.run(`define relation knows from Person to Person { since: int? };`)
	rng := rand.New(rand.NewPCG(5, 6))
	for range 2 * n {
		since := ""
		if rng.IntN(2) == 0 {
			since = fmt.Sprintf("{since: %d}", 1990+rng.IntN(30))
		}
		s.run(fmt.Sprintf("relate @p%d ~knows%s~> @p%d;", rng.IntN(n), since, rng.IntN(n)))
	}
	return s
}

// runWith runs a query with streaming on or off, returning its result
// and, through Trace, how many rows the source produced.
func runWith(s *session, st lang.Stmt, noStream, noPlanner bool) (string, int, error) {
	tx := s.db.Begin(engine.TxOptions{User: "tester"})
	defer tx.Rollback()
	source := -1
	ctx := &Context{Tx: tx, Handles: s.handles, NoStream: noStream, NoPlanner: noPlanner}
	ctx.Trace = func(step lang.Step, rows int, _ time.Duration) {
		if step == nil && source < 0 {
			source = rows
		}
	}
	res, err := Exec(ctx, st)
	if err != nil {
		return "", source, err
	}
	return render(res), source, nil
}

// Pipelines that end with a limit give the same rows streamed as when
// every step runs to the end.
func TestStreamMatchesFullRun(t *testing.T) {
	n := 300
	s := streamData(t, n)
	rng := rand.New(rand.NewPCG(8, 9))
	pick := func(xs ...string) string { return xs[rng.IntN(len(xs))] }
	steps := []func() string{
		func() string { return fmt.Sprintf("where p.age > %d", rng.IntN(60)) },
		func() string { return fmt.Sprintf("where p.city = %q", pick("Oslo", "Lima", "x")) },
		func() string { return fmt.Sprintf("where search(p.bio, %q)", pick("alpha", "beta -gamma", "al*")) },
		func() string { return "where p.age / 0 > 1" },
		func() string { return "follow p ~knows~> f" + fmt.Sprint(rng.IntN(1000)) },
		func() string { return "let a" + fmt.Sprint(rng.IntN(1000)) + " = p.age + 1" },
		func() string { return fmt.Sprintf("skip %d", rng.IntN(20)) },
		func() string { return fmt.Sprintf("limit %d", rng.IntN(30)) },
	}
	matched, failed, spared, streamed := 0, 0, 0, 0
	for range 400 {
		q := "find Person p"
		for range rng.IntN(4) {
			q += " | " + steps[rng.IntN(len(steps))]()
		}
		if rng.IntN(5) == 0 {
			q += " | show p.email, p.age"
		}
		q += fmt.Sprintf(" | limit %d", rng.IntN(40))
		if rng.IntN(4) == 0 {
			q += pick(" | sort p.email", " | show p.name", " | limit 3")
		}
		st, err := lang.ParseStatement(q)
		if err != nil {
			continue // a follow variable that a show hid, say
		}
		for _, noPlanner := range []bool{false, true} {
			want, wsrc, werr := runWith(s, st, true, noPlanner)
			got, gsrc, gerr := runWith(s, st, false, noPlanner)
			switch {
			case werr != nil && gerr != nil:
				failed++
			case werr != nil:
				spared++ // streamed, rows past the limit that raise it aren't reached
			case gerr != nil:
				t.Errorf("%s (planner %v):\n streamed: %v\n full gives %s", q, !noPlanner, gerr, want)
			case got != want:
				t.Errorf("%s (planner %v):\n streamed %s\n     full %s", q, !noPlanner, got, want)
			default:
				matched++
				if gsrc < wsrc {
					streamed++
				}
			}
		}
	}
	t.Logf("%d matched (%d reading fewer source rows), %d failed both ways, %d failed only in full", matched, streamed, failed, spared)
	if matched < 400 || streamed < 100 {
		t.Errorf("too few cases exercised: %d matched, %d streamed", matched, streamed)
	}
}

// A limit after a filter and a follow stops reading the source once it
// has its rows.
func TestStreamStopsEarly(t *testing.T) {
	n := 300
	s := streamData(t, n)
	for _, c := range []struct {
		q       string
		maxRead int
	}{
		{"find Person p | limit 5", 5},
		{"find Person p | where p.age >= 0 | limit 5", 40},
		{"find Person p | where search(p.bio, \"alpha\") | limit 5", 60},
		{"find Person p | follow p ~knows~> f | show f.name | limit 5", 40},
		{"find Person p | skip 10 | limit 5", 15},
		{"find Person p | limit 0", 0},
	} {
		st, err := lang.ParseStatement(c.q)
		if err != nil {
			t.Fatal(err)
		}
		_, read, err := runWith(s, st, false, false)
		if err != nil {
			t.Fatalf("%s: %v", c.q, err)
		}
		_, all, _ := runWith(s, st, true, false)
		if read > c.maxRead || read >= all && all > c.maxRead {
			t.Errorf("%s: read %d source rows (at most %d wanted; %d without streaming)", c.q, read, c.maxRead, all)
		}
	}
	// Steps that need every row still read them all.
	for _, q := range []string{
		"find Person p | sort p.email | limit 5",
		"find Person p | distinct p.city | limit 2",
		"find Person p | group by p.city as c | limit 2",
		"find Person p | show count(p) | limit 1",
	} {
		st, err := lang.ParseStatement(q)
		if err != nil {
			t.Fatal(err)
		}
		_, read, err := runWith(s, st, false, true) // the planner reads a top-N from an index
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if read != n {
			t.Errorf("%s: read %d source rows, want all %d", q, read, n)
		}
	}
}
