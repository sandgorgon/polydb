package query

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
)

// runPlanned runs a query with or without the planner and returns its
// rows, and its error's code.
func (s *session) runPlanned(src string, noPlanner bool) (string, string) {
	s.t.Helper()
	st, err := lang.ParseStatement(src)
	if err != nil {
		s.t.Fatalf("%s: %v", src, err)
	}
	tx := s.db.Begin(engine.TxOptions{User: "tester"})
	defer tx.Rollback()
	res, err := Exec(&Context{Tx: tx, Handles: s.handles, NoPlanner: noPlanner}, st)
	if err != nil {
		e, ok := err.(*lang.Error)
		if !ok {
			s.t.Fatalf("%s: %v", src, err)
		}
		return "", e.Code
	}
	return fmt.Sprint(res.Rows), ""
}

// A hash join gives the rows, order and errors of trying every
// combination, whatever the values: nulls, missing fields, several types
// in an any field, references against IDs, long texts, collections.
func TestHashJoinMatchesScan(t *testing.T) {
	long := strings.Repeat("long ", 80)
	hashed, matched, failed := 0, 0, 0
	for seed := range uint64(6) {
		rng := rand.New(rand.NewPCG(seed, 7))
		s := newSession(t)
		s.run(`define kind B { n: int, i: int?, t: text?, x: any, id2: id?, f: float, d: decimal? };
			define kind A { n: int, i: int?, t: text?, x: any, r: ref<B>?, f: float, d: decimal? }`)
		mixed := seed%2 == 1 // an any field with one type, or several
		val := func() string {
			if !mixed {
				return pick(rng, "1", "2", "3", "null")
			}
			return pick(rng, "1", "2", "null", `"1"`, `"a"`, "1.0", "[1]", "true")
		}
		opt := func(format string, n int) string {
			if rng.IntN(5) == 0 {
				return "null"
			}
			return fmt.Sprintf(format, rng.IntN(n))
		}
		text := func() string { return pick(rng, `null`, `"a"`, `"b"`, `"`+long+`1"`, `"`+long+`2"`) }
		for i := range 30 {
			s.run(fmt.Sprintf(`create B @b%d { n: %d, i: %s, t: %s, x: %s, f: %d.5, d: %s }`, i, i, opt("%d", 8), text(), val(), rng.IntN(4), opt("1.%d0d", 3)))
			s.run(fmt.Sprintf(`update @b%d set id2 = @b%d::id`, i, rng.IntN(i+1)))
		}
		for i := range 25 {
			ref := "null"
			if rng.IntN(4) > 0 {
				ref = fmt.Sprintf("@b%d", rng.IntN(30))
			}
			s.run(fmt.Sprintf(`create A { n: %d, i: %s, t: %s, x: %s, r: %s, f: %d.5, d: %s }`, i, opt("%d", 8), text(), val(), ref, rng.IntN(4), opt("1.%dd", 3)))
		}
		for _, q := range []string{
			`find A a, B b | where a.i = b.i`,
			`find B b, A a | where a.i = b.i`,
			`find A a, B b | where b.i = a.i and b.n < 20 and a.f = b.f`,
			`find A a, B b | where a.t = b.t`,
			`find A a, B b | where a.x = b.x`,
			`find A a, B b | where a.x = b.i`,
			`find A a, B b | where a.r = b.id2`,
			`find A a, B b | where a.d = b.d`,
			`find A a, B b | where a.f = b.i + 0.5d`,
			`find A a, B b | where a.i = b.d`,
			`find A a, B b | where a.i + 1 = b.i * 2`,
			`find A a, B b | where a.i / (b.i - 3) = b.i`,
			`find A a, B b, A c | where a.i = b.i and b.t = c.t and c.n != a.n`,
			`find A a, B b | where a.i = b.i and 10 / b.n > 0`,
			`find A a, b | where a.n = b.n`,
			`find A a, B b | where a.i < b.i`,
		} {
			vars := strings.Split(strings.TrimPrefix(q[:strings.Index(q, " |")], "find "), ", ")
			var shown []string
			for _, v := range vars {
				shown = append(shown, v[strings.LastIndex(v, " ")+1:]+".n")
			}
			q += " | show " + strings.Join(shown, ", ")
			if strings.Contains(s.planOf(q), "hashed") {
				hashed++
			}
			rows, code := s.runPlanned(q, false)
			wantRows, wantCode := s.runPlanned(q, true)
			if wantCode != "" {
				failed++
			} else if wantRows != "[]" {
				matched++
			}
			if code != wantCode && !(wantCode != "" && code == "") || code == "" && wantCode == "" && rows != wantRows {
				t.Errorf("seed %d %s:\n got %s %s\nwant %s %s", seed, q, code, rows, wantCode, wantRows)
			}
		}
	}
	t.Logf("%d hashed, %d gave rows, %d failed", hashed, matched, failed)
	if hashed < 50 || matched < 40 || failed == 0 {
		t.Errorf("%d hashed, %d gave rows, %d failed: too few to mean much", hashed, matched, failed)
	}
}

// Joining without an index reads each kind once, and rows dropped on the
// way don't count against the statement's memory.
func TestHashJoinLarge(t *testing.T) {
	s := newSession(t)
	s.run(`define kind A { n: int }; define kind B { n: int, g: int }`)
	var b strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b, "create A { n: %d }; create B { n: %d, g: %d };", i, 3999-i, i%7)
	}
	s.run(b.String())
	st, err := lang.ParseStatement(`find A a, B b | where a.n = b.n and b.g = 3 | show count(), sum(a.n - b.n)`)
	if err != nil {
		t.Fatal(err)
	}
	tx := s.db.Begin(engine.TxOptions{})
	defer tx.Rollback()
	began := time.Now()
	set := DefaultSettings
	set.MaxMemory = 8 << 20
	res, err := Exec(&Context{Tx: tx, Settings: set}, st)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(res.Rows); got != "[[571 0]]" {
		t.Errorf("got %s", got)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("took %v", d) // every combination is 16 million
	}
	for _, c := range []struct{ q, want string }{
		{`find A a, B b | where a.n = b.n`, "a: scan; b: scan hashed"},
		{`find A a, B b | where a.n < b.n`, "a: scan; b: scan"},
	} {
		if got := s.planOf(c.q); got != c.want {
			t.Errorf("%s: plan %s, want %s", c.q, got, c.want)
		}
	}
	s.run(`define index b_n on B(n)`)
	if err := s.db.WaitIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := s.planOf(`find A a, B b | where a.n = b.n`); !strings.Contains(got, "b: index b_n per row") {
		t.Errorf("with an index: %s", got)
	}
}
