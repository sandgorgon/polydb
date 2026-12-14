package session

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
	"github.com/sandgorgon/polydb/internal/transfer"
)

const ruleSetup = `
	define kind P { n: int unique };
	define kind X { n: int unique };
	define rule together as find P p | follow p ~at~> x <~at~ P q | where p.n < q.n
		| group by p as a, q as b | infer a ~met { times: count() }~> b;
	define rule apart as find P p, P q | where p.n < q.n and not exists(p ~met~ q) | infer p ~unmet~> q;`

const ruleRows = `find P p | follow p ~met|unmet r~> q | sort p.n, q.n, r::type | show p.n, q.n, r::type, r.times, r::rule`

func rowsOf(t *testing.T, eng *engine.Engine, db, q string) string {
	t.Helper()
	s := New(eng, security.AdminUser)
	defer s.Close()
	res, err := s.Exec(context.Background(), "use "+db+";"+q, nil)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return rowsText(res[len(res)-1])
}

// Whatever changed since the last run, running the rules again gives what
// running them for the first time does, and a second run changes nothing.
func TestRulesRefresh(t *testing.T) {
	eng := memEngine(t)
	mustExec(t, eng, "", `create database test; create database fresh`)
	mustExec(t, eng, "test", ruleSetup)
	rng := rand.New(rand.NewPCG(5, 6))
	in := map[[2]int]bool{}
	people := map[int]bool{}
	for n := range 6 {
		mustExec(t, eng, "test", fmt.Sprintf("create X { n: %d }", n))
	}
	total := 0
	for round := range 40 {
		for range 1 + rng.IntN(6) {
			p, x := rng.IntN(10), rng.IntN(6)
			switch {
			case !people[p]:
				mustExec(t, eng, "test", fmt.Sprintf("create P { n: %d }", p))
				people[p] = true
			case rng.IntN(8) == 0:
				mustExec(t, eng, "test", fmt.Sprintf("find P p | where p.n = %d | delete p", p))
				delete(people, p)
				for k := range in {
					if k[0] == p {
						delete(in, k)
					}
				}
			case in[[2]int{p, x}]:
				mustExec(t, eng, "test", fmt.Sprintf("find P p | follow p ~at r~> X x | where p.n = %d and x.n = %d | unrelate r", p, x))
				delete(in, [2]int{p, x})
			default:
				mustExec(t, eng, "test", fmt.Sprintf("find P p, X x | where p.n = %d and x.n = %d | relate p ~at~> x", p, x))
				in[[2]int{p, x}] = true
			}
		}
		mustExec(t, eng, "test", "run rules")
		got := rowsOf(t, eng, "test", ruleRows)

		// The same data, and the rules run once.
		mustExec(t, eng, "", "drop database fresh; create database fresh")
		var b strings.Builder
		b.WriteString(ruleSetup)
		for n := range 6 {
			fmt.Fprintf(&b, "create X @x%d { n: %d };", n, n)
		}
		for p := range people {
			fmt.Fprintf(&b, "create P @p%d { n: %d };", p, p)
		}
		for k := range in {
			fmt.Fprintf(&b, "relate @p%d ~at~> @x%d;", k[0], k[1])
		}
		mustExec(t, eng, "fresh", b.String()+"run rules")
		if want := rowsOf(t, eng, "fresh", ruleRows); got != want {
			t.Fatalf("round %d:\n refreshed %s\n     fresh %s", round, got, want)
		}
		total += len(got)
		if again := rowsOf(t, eng, "test", "run rules"); strings.Count(again, "0") < 6 {
			t.Fatalf("a second run changed something: %s", again)
		}
	}
	if total == 0 {
		t.Error("nothing was inferred")
	}
}

// Runs at the same time give the relations once.
func TestRulesConcurrent(t *testing.T) {
	eng := memEngine(t)
	mustExec(t, eng, "", `create database test`)
	mustExec(t, eng, "test", ruleSetup+`create X @x { n: 1 }`)
	for i := range 12 {
		mustExec(t, eng, "test", fmt.Sprintf(`create P { n: %d }; find P p, X x | where p.n = %d | relate p ~at~> x`, i, i))
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 5 {
				if err := execAs(t, eng, security.AdminUser, "test", "run rules"); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := rowsOf(t, eng, "test", "find P p | follow p ~met~> q | show count()"); !strings.Contains(n, "66") {
		t.Errorf("%s relations, want 66", n)
	}
}

func TestRulesPermissions(t *testing.T) {
	eng := memEngine(t)
	mustExec(t, eng, "", `create database test; create user u password "passw0rd-long"`)
	mustExec(t, eng, "test", ruleSetup+`grant read on kind test.P to u; grant relate on kind test.P to u`)
	fails := func(q string) {
		t.Helper()
		if err := execAs(t, eng, "u", "test", q); err == nil || !strings.Contains(err.Error(), "permission") {
			t.Errorf("%s: %v, want a permission error", q, err)
		}
	}
	fails("run rules")
	fails("run rule together")
	fails("explain run rules")
	fails("drop rule together")
	fails("define rule r as find P p | infer p ~x~> p")
	mustExec(t, eng, "test", `grant read on database test to u; grant relate on database test to u`)
	if err := execAs(t, eng, "u", "test", "run rules"); err != nil {
		t.Error(err)
	}
	fails("drop rule together")
}

// Rules, and which relations are theirs, survive a restart, backups and
// exports, and need a data directory earlier versions refuse.
func TestRulesStored(t *testing.T) {
	ctx := context.Background()
	fs := vfs.NewMem()
	open := func() *engine.Engine {
		eng, err := engine.Open(engine.Options{Dir: "/data", FS: fs, HistorySweep: -1, StatsRefresh: -1})
		if err != nil {
			t.Fatal(err)
		}
		return eng
	}
	eng := open()
	mustExec(t, eng, "", `create database test`)
	mustExec(t, eng, "test", ruleSetup+`create X @x { n: 1 };
		create P @a { n: 1 }; create P @b { n: 2 }; create P @c { n: 3 };
		relate @a ~at~> @x; relate @b ~at~> @x; relate @c ~met { times: 9 }~> @a; run rules`)
	want := rowsOf(t, eng, "test", ruleRows)
	eng.Close()
	eng = open()
	defer eng.Close()
	check := func(db string) {
		t.Helper()
		if got := rowsOf(t, eng, db, ruleRows); got != want {
			t.Errorf("%s: %s\nwant %s", db, got, want)
		}
		mustExec(t, eng, db, "run rules")
		if got := rowsOf(t, eng, db, ruleRows); got != want {
			t.Errorf("%s, after a run: %s\nwant %s", db, got, want)
		}
	}
	check("test")
	db, _ := eng.Database("test")
	info, err := db.Backup(ctx, fs, "/backup")
	if err != nil || info.Format != 2 {
		t.Fatalf("backup: %v, %v", info, err)
	}
	if _, _, err := eng.RestoreDatabase(ctx, "restored", fs, "/backup"); err != nil {
		t.Fatal(err)
	}
	check("restored")
	for _, newIDs := range []bool{false, true} {
		var buf bytes.Buffer
		if _, err := transfer.ExportDatabase(ctx, db, &buf, transfer.Native); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprint("imported_", newIDs)
		mustExec(t, eng, "", "create database "+name)
		dst, _ := eng.Database(name)
		if _, err := transfer.ImportDatabase(ctx, dst, &buf, transfer.ImportOptions{NewIDs: newIDs}); err != nil {
			t.Fatal(err)
		}
		check(name)
	}
}
