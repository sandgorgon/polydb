package query

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sandgorgon/polydb/internal/lang"
)

func TestShortest(t *testing.T) {
	s := newSession(t)
	s.run(`
define kind P { n: text };
define kind shortest { n: text };
create P @a { n: "a" }; create P @b { n: "b" }; create P @c { n: "c" }; create P @d { n: "d" }; create P @z { n: "z" };
create shortest @s { n: "s" }; create shortest @u { n: "u" };
relate @a ~k~> @b; relate @b ~k~> @c; relate @c ~k~> @d; relate @a ~j{w: 1}~> @c; relate @d ~k~> @a;
relate @s ~k~> @u;
`)
	s.want(`find @a as p | follow shortest p ~k*~> P f | show f.n`, `"b"; "c"; "d"`)
	s.want(`find @a as p | follow shortest path r = p ~k|j*~> f | show f.n, len(r)`, `"b" | 1; "c" | 1; "d" | 2`)
	s.want(`find @a as p | follow shortest p ~k*2..2~> f | show f.n`, `"c"`)
	s.want(`find @a as p | follow shortest p <~k*~ f | show f.n`, `"d"; "c"; "b"`)
	s.want(`find @a as p | follow shortest p ~k*~ f | show f.n`, `"b"; "d"; "c"`)
	s.want(`find @a as p | follow shortest p ~j{w: 1}*~> f | show f.n`, `"c"`)
	s.want(`find P a, P b | where a.n = "a" and b.n = "d" | match shortest path r = a ~k|j*~> b | show len(r)`, `2`)
	s.want(`find P a, P b | where a.n = "a" and b.n = "z" | match shortest path r = a ~**~> b | show len(r)`, ``)
	s.want(`find @a as p | follow shortest p ~k*1..1~> x ~k*~> y | show x.n, y.n`, `"b" | "c"; "b" | "d"; "b" | "a"`)
	// Names keep working: a variable, and a kind, called shortest.
	s.want(`find P shortest | where shortest.n = "a" | follow shortest ~k~> f | show f.n`, `"b"`)
	s.want(`find @u as y | match shortest x ~k*~> y | show x.n`, `"s"`)
	s.wantErr(`find @a as p | follow shortest p ~k~> f`, "syntax", "multi-hop")
	s.want(`find @a as p | follow shortest p ~k*~> f | limit 1 | show f.n`, `"b"`)
	st, err := lang.ParseStatement(`find p | follow shortest path r = p ~k*~> f`)
	if err != nil {
		t.Fatal(err)
	}
	if got := lang.Format(st); got != `find p | follow shortest path r = p ~k*~> f` {
		t.Error(got)
	}
}

// On random graphs, shortest reaches the nodes the plain pattern does,
// each once, by a path as short as the shortest it finds, and past the
// depth where the plain pattern stops.
func TestShortestRandom(t *testing.T) {
	for seed := range uint64(12) {
		rng := rand.New(rand.NewPCG(seed, 1))
		s := newSession(t)
		const n = 9
		s.run(`define kind P { n: int }`)
		for i := range n {
			s.run(fmt.Sprintf(`create P @n%d { n: %d }`, i, i))
		}
		for range 14 {
			s.run(fmt.Sprintf(`relate @n%d ~k~> @n%d`, rng.IntN(n), rng.IntN(n)))
		}
		for _, edge := range []string{"~k*~>", "<~k*~", "~k*~", "~k*1..2~>"} {
			rows := func(word string) map[string][]string {
				out := map[string][]string{}
				res, err := s.exec(`find @n0 as p | follow ` + word + `path r = p ` + edge + ` f | show f.n, len(r)`)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range res.Rows {
					k := fmt.Sprint(r[0])
					out[k] = append(out[k], fmt.Sprint(r[1]))
				}
				return out
			}
			all, short := rows(""), rows("shortest ")
			if len(all) != len(short) {
				t.Fatalf("seed %d %s: reached %d nodes, want %d", seed, edge, len(short), len(all))
			}
			for k, ls := range all {
				if got := strings.Join(short[k], ","); got != slices.Min(ls) {
					t.Errorf("seed %d %s: to %s length %s, want %s", seed, edge, k, got, slices.Min(ls))
				}
			}
		}
	}
	// A chain longer than max_depth, which caps only the plain pattern.
	s := newSession(t)
	s.run(`define kind P { n: int }; create P @n0 { n: 0 }`)
	for i := 1; i <= 25; i++ {
		s.run(fmt.Sprintf(`create P @n%d { n: %d }; relate @n%d ~k~> @n%d`, i, i, i-1, i))
	}
	s.want(`find @n0 as p | follow p ~k*~> f | show count()`, `10`)
	s.want(`find @n0 as p | follow shortest p ~k*~> f | show count()`, `25`)
	s.want(`find @n0 as p | follow shortest path r = p ~k*~> f | sort len(r) desc | limit 1 | show nodes(r)[25].n`, `25`)
}
