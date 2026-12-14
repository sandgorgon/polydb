package session

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/security"
)

// Queues, sets and maps stored item by item behave exactly as whole ones:
// random statements give the same results and errors on an engine that
// stores almost every collection by item and one that stores none so.
func TestItemsMatchWhole(t *testing.T) { itemsMatchWhole(t, "") }

// The same with indexes on the elements of collections.
func TestItemsMatchWholeIndexed(t *testing.T) {
	itemsMatchWhole(t, `; define index ks on K(s); define index krs on K(rs, name); define index kls on K(ls)`)
}

func itemsMatchWhole(t *testing.T, indexes string) {
	ctx := context.Background()
	setup := `create database d; use d;
		define kind K {
			name: text,
			f: queue.fifo<int>, l: queue.lifo<any>, r: queue.ring<int, 6>, b: queue.fifo<int, max 9>,
			hi: queue.priority<text>, lo: queue.priority<int, low>,
			s: set<int>?, st: set<union<int | float | decimal | text>>?, m: map<text, int>?, md: map<decimal(5, 1), decimal>?, rs: set<ref<K>>?, rm: map<ref, int>?, um: union<map<text, int> | map<text, text>>?, mm: map<text, map<text, int>>?,
			a: any, u: union<set<int> | map<text, int> | int>?, ls: list<int>?,
			lim: set<int>? check len(lim) < 12,
			h: map<text, int>? history
		};`
	var ss [2]*Session
	var dbs [2]*engine.DB
	for i, threshold := range []int{3, 1 << 30} {
		eng, err := engine.Open(engine.Options{ItemThreshold: threshold, HistorySweep: -1, StatsRefresh: -1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { eng.Close() })
		ss[i] = New(eng, security.AdminUser)
		t.Cleanup(ss[i].Close)
		if _, err := ss[i].Exec(ctx, strings.TrimSuffix(setup, ";")+indexes, nil); err != nil {
			t.Fatal(err)
		}
		dbs[i], _ = eng.Database("d")
	}

	rng := rand.New(rand.NewPCG(41, 42))
	pick := func(xs ...string) string { return xs[rng.IntN(len(xs))] }
	num := func() string { return fmt.Sprint(rng.IntN(16)) }
	key := func() string { return fmt.Sprintf("%q", string(rune('a'+rng.IntN(14)))) }
	many := func(n int, item func() string) string {
		out := ""
		for i := range rng.IntN(n) {
			if i > 0 {
				out += ", "
			}
			out += item()
		}
		return out
	}
	set := func() string { return "{" + many(12, num) + "}" }
	mapOf := func(v func() string) string {
		seen := map[string]bool{}
		out := ""
		for range rng.IntN(10) {
			if k := key(); !seen[k] {
				if len(seen) > 0 {
					out += ", "
				}
				seen[k] = true
				out += k + ": " + v()
			}
		}
		return "{" + out + "}"
	}
	intMap := func() string { return mapOf(num) }
	mixed := func() string { return pick(num(), num()+".0", num()+"d", key()) }
	at := func() string { return "x" + fmt.Sprint(rng.IntN(3)) }
	on := func(s string) string { return fmt.Sprintf("find K k | where k.name = %q | %s", at(), s) }
	upd := func(s string) string { return on("update k set " + s) }
	push := func(q, v string) string { return on("push k." + q + " " + v) }
	statements := []func() string{
		func() string { return push("f", num()) },
		func() string { return push("l", mixed()) },
		func() string { return push("r", num()) },
		func() string { return push("b", pick(num(), num(), num(), key())) },
		func() string { return push("hi", key()+" priority "+pick("-5", "0", "1", "1", "9")) },
		func() string { return push("lo", num()+" priority "+pick("-5", "0", "1", "1", "9")) },
		func() string { return push("hi", key()+" priority "+num()) },
		func() string { return push("lo", num()+" priority "+num()) },
		func() string { return on("pop " + pick("", "2 from ") + "k." + pick("hi", "lo") + " as v | show v") },
		func() string {
			return on("pop " + pick("", "3 from ", "20 from ") + "k." + pick("f", "l", "r", "b", "hi", "lo") + " as v | show v")
		},
		func() string { return upd("s " + pick("=", "++=", "++=", "--=") + " " + set()) },
		func() string { return upd("s --= {" + many(5, num) + "}") },
		func() string { return upd("lim " + pick("=", "++=") + " " + set()) },
		func() string { return upd("st " + pick("=", "++=", "++=", "--=") + " {" + many(8, mixed) + "}") },
		func() string {
			return upd(pick("m", "h", "a", "u") + " " + pick("=", "++=", "++=") + " " + intMap())
		},
		func() string { return upd(pick("m", "h", "a", "s") + " --= {" + many(5, key) + "}") },
		func() string {
			return upd(pick("m", "h", "a", "u") + "[" + key() + "] " + pick("=", "=", "=", "+=") + " " + pick(num(), num(), num(), key()))
		},
		func() string { return upd("md[" + num() + pick("", "d", ".5d", ".25d") + "] = " + num()) },
		func() string { return upd("um " + pick("=", "++=") + " " + intMap()) },
		func() string { return upd("um[" + key() + "] = " + num()) },
		func() string { return upd("ls = [len(m), len(s), len(hi)]") },
		func() string { return on("update k set s = null, m = null") },
		func() string {
			return fmt.Sprintf("find K k, K j | where k.name = %q | let i = j::id | update k set ", at()) +
				pick("rs ++= {j}", "rs ++= {j}", "rs --= {i}", "rm[j] = 1", "rm[j] = 2", "rm --= {i}", "rm --= [j]", "a = {1: 2, 2: 3, 3: 4, 4: 5}", "a = {1, 2.0, 3d, 4, 5}", "a ++= {1d, 2, 3.0}")
		},
		func() string { return upd("md = {" + num() + "d: 1d}") },
		func() string { return upd("mm = " + mapOf(intMap)) },
		func() string { return upd("mm[" + key() + "] = " + intMap()) },
		func() string { return upd("mm[" + key() + "][" + key() + "] = " + num()) },
		func() string { return upd("ls = [" + many(9, num) + "]") },
		func() string { return upd("f = [" + many(9, num) + "]") },
		func() string { return upd("a = " + pick("k.s", "k.f", "k.hi", "k.m", "k.l", "7", "null")) },
		func() string { return upd("u = " + pick("k.s", "k.m", "7", "null")) },
		func() string { return on("update k unset " + pick("s", "st", "m", "md", "mm", "a", "u", "h")) },
		func() string { return on("push k.a " + num()) },
		func() string { return on("pop k.a as v | show v") },
		func() string { return on("update k set name = k.name") },
		func() string { return on("delete k") },
		func() string {
			return fmt.Sprintf(`create K { name: "x%d", s: %s, m: %s }`, rng.IntN(6), set(), intMap())
		},
		func() string {
			return fmt.Sprintf(`create K { name: "x%d", s: %s, m: %s }`, rng.IntN(3), set(), intMap())
		},
		func() string { return "rollback" },
		func() string { return "begin" },
		func() string { return "commit" },
	}
	reads := []func() string{
		func() string {
			return "find K k | show k.name, len(k.f), peek(k.f), len(k.l), peek(k.l), peek(k.r), len(k.b), peek(k.hi), peek(k.lo), len(k.s), len(k.m), len(k.h)"
		},
		func() string {
			return "find K k | show " + num() + " in k.s, k.st has " + mixed() + ", k.s contains " + num() + ", " + key() + " not in k.m, k.f has " + num() + ", " + num() + " in k.ls"
		},
		func() string {
			return "find K k | show k.m[" + key() + "], k.m.a, k.h[" + key() + "], k.md[" + num() + "]"
		},
		func() string {
			return "find K k, K j | let i = j::id | where j in k.rs or i in k.rs or k.rm has i or j in k.rm or k.rm[j] = 2 | show k.name, j.name"
		},
		func() string {
			return "find K k | show k.m[k.a], k.a[k.u], len(k.um), null in k.s, [1] in k.s, len(k.rs)"
		},
		func() string { return "find K k | show k.a[" + key() + "]" },
		func() string { return "find K k | show len(k.a), " + key() + " in k.a" },
		func() string { return "find K k | where exists(k.m[" + key() + "]) | show k.name" },
		func() string { return "find K k | show k.name, k.f, k.l, k.r, k.b, k.hi, k.lo" },
		func() string { return "find K k | show k.s, k.st, k.m, k.md, k.mm, k.a, k.u, k.ls, k.lim, k.h" },
	}
	ids := regexp.MustCompile("#?[0-9A-HJKMNP-TV-Z]{26}")
	run := func(s *Session, q string) string {
		res, err := s.Exec(ctx, q, nil)
		if err != nil {
			return "error " + ids.ReplaceAllString(err.Error(), "id")
		}
		return ids.ReplaceAllString(rowsText(res[len(res)-1]), "id")
	}
	failed, byItem := map[string]int{}, 0
	n := 6000
	if testing.Short() {
		n = 1000
	}
	for i := range n {
		list := statements
		if rng.IntN(3) == 0 {
			list = reads
		}
		q := list[rng.IntN(len(list))]()
		got, want := run(ss[0], q), run(ss[1], q)
		if got != want {
			t.Fatalf("statement %d: %s\n by item: %s\n   whole: %s", i, q, got, want)
		}
		if strings.Contains(want, "txn_aborted") {
			run(ss[0], "rollback")
			run(ss[1], "rollback")
		}
		if len(want) > 6 && want[:6] == "error " {
			failed[want]++
		}
		if i%200 == 0 {
			c, err := dbs[0].VerifyItems()
			if err != nil {
				t.Fatalf("after statement %d (%s): %v", i, q, err)
			}
			byItem += c
			if err := dbs[0].VerifyIndexes(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, s := range ss {
		s.Exec(ctx, "commit", nil)
	}
	total := 0
	for _, c := range failed {
		total += c
	}
	if testing.Verbose() {
		for e, c := range failed {
			t.Logf("%d × %s", c, e)
		}
	}
	t.Logf("%d statements, %d failing the same way (%d different errors); %d collections found by item", n, total, len(failed), byItem)
	if byItem < n/200 || total > n/2 {
		t.Errorf("too little exercised: %v", failed)
	}
	// Deleting everything leaves no item behind.
	for _, s := range ss {
		if _, err := s.Exec(ctx, "find K k | delete k", nil); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := dbs[0].VerifyItems(); c != 0 || err != nil {
		t.Errorf("after deleting all: %d, %v", c, err)
	}
}

// The same for cases the random statements rarely meet.
func TestItemsMatchWholeCases(t *testing.T) {
	var out [2][]string
	statements := []string{
		`define kind T { n: int }; define kind C { q: queue.priority<int>, rs: set<ref<T>>?, rm: map<ref, int>?, a: any, m: map<text, int>?, s: set<int>?, é: set<int>? check len(é) < 8 }`,
		`create T { n: 1 }; create T { n: 2 }; create T { n: 3 }; create T { n: 4 }; create T { n: 5 }; create T { n: 6 }`,
		`create C { rs: {}, rm: {}, m: {}, s: {1, 2, 3, 4, 5}, é: {1, 2, 3, 4} }`,
		`find C c, T t | where t.n < 6 | update c set rs ++= {t}, rm[t] = t.n`,
		`find C c, T t | let i = t::id | show t.n, t in c.rs, i in c.rs, c.rs has t, c.rm has i, i not in c.rm, c.rm[t]`,
		`find C c, T t | where t.n = 1 | update c set rm --= [t], rs --= [t]`,
		`find C c, T t | where t.n = 2 | let i = t::id | update c set rm --= {i}, rs --= {i}`,
		`find C c, T t | where t.n = 2 | let i = t::id | update c set rm --= [i], rs --= [i]`,
		`find C c, T t | show t.n, t in c.rs, c.rm[t]`,
		`find T t | where t.n = 3 | delete t`,
		`find C c, T t | where t.n = 6 | update c set rs ++= {t}`,
		`find C c | show len(c.rs), len(c.rm)`,
		`find C c | push c.q 1 priority 5`, `find C c | push c.q 2 priority 5`, `find C c | push c.q 3 priority 4`,
		`find C c | push c.q 4 priority 1`, `find C c | push c.q 5 priority 2`, `find C c | push c.q 6 priority 0`,
		`find C c | pop c.q as v | show v`, `find C c | pop c.q as v | show v`,
		`find C c | push c.q 7 priority 9`, `find C c | push c.q 8 priority -9`,
		`find C c | show peek(c.q), c.q`, `find C c | pop 3 from c.q as v | show v`, `find C c | show c.q`,
		`find C c | update c set a = {1, 2.0, 3d, 4, 5}`,
		`find C c | update c set a ++= {1.0, 2, 3, 4d, 6.5}`, `find C c | show c.a, 2 in c.a, 2.0 in c.a, 6.5d in c.a`,
		`find C c | update c set a --= [1d, 2, 7]`, `find C c | show c.a`,
		`find C c | update c set a = {1: 2, 2: 3, 3: 4, 4: 5}`, `find C c | update c set a[1.0] = null`, `find C c | update c set a[null] = 1`,
		`find C c | show c.a, c.a[1], c.a[null], null in c.a, c.a[2.0], c.a[[1]]`,
		`find C c | show c.s has null`, `find C c | update c set s --= [2, 3]`, `find C c | update c set s ++= [2, 3]`, `find C c | show c.s`,
		`find C c | update c set é ++= {5, 6, 7}`, `find C c | update c set é ++= {8, 9}`, `find C c | show c.é`,
		`find C c | update c set rs = null`, `find C c | show c.rs`,
	}
	ids := regexp.MustCompile("#?[0-9A-HJKMNP-TV-Z]{26}")
	for i, threshold := range []int{2, 1 << 30} {
		eng, err := engine.Open(engine.Options{ItemThreshold: threshold, HistorySweep: -1, StatsRefresh: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer eng.Close()
		s := New(eng, security.AdminUser)
		defer s.Close()
		if _, err := s.Exec(context.Background(), `create database d; use d`, nil); err != nil {
			t.Fatal(err)
		}
		db, _ := eng.Database("d")
		for _, q := range statements {
			res, err := s.Exec(context.Background(), q, nil)
			r := fmt.Sprint(err)
			if err == nil {
				r = rowsText(res[len(res)-1])
			}
			out[i] = append(out[i], ids.ReplaceAllString(r, "id"))
			if _, err := db.VerifyItems(); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	for i, q := range statements {
		t.Logf("%s\n   %s", q, out[0][i])
		if out[0][i] != out[1][i] {
			t.Errorf("%s\n by item: %s\n   whole: %s", q, out[0][i], out[1][i])
		}
	}
}
