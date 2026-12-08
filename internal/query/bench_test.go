package query

import (
	"fmt"
	"testing"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/internal/storage/lsm"
	"github.com/sandgorgon/polydb/value"
)

// BenchmarkQueries times common query shapes on 20,000 people (each
// knowing five others in their city) and 2,000 orders, with the planner
// and, for single kinds, without it (joins without it take minutes), in
// memory and on disk (a 4 MiB memtable, so the data is in tables, read
// through the block cache).
func BenchmarkQueries(b *testing.B) {
	for _, disk := range []bool{false, true} {
		name := "memory"
		if disk {
			name = "disk"
		}
		b.Run(name, func(b *testing.B) { benchQueries(b, disk) })
	}
}

func benchQueries(b *testing.B, disk bool) {
	s := newSession(b)
	if disk {
		eng, err := engine.Open(engine.Options{Dir: b.TempDir(), Storage: lsm.Options{MemtableSize: 4 << 20}})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { eng.Close() })
		if s.db, err = eng.CreateDatabase("test"); err != nil {
			b.Fatal(err)
		}
	}
	s.run(`
define kind P { email: text unique, age: int, city: text, bio: text };
define index p_age on P(age);
define index p_city_age on P(city, age);
define text index p_bio on P(bio);
define kind O { owner: ref<P>, total: int };
define index o_owner on O(owner);
`)
	words := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta"}
	ids := make([]value.ID, 20000)
	err := s.db.Update(func(tx *engine.Tx) error {
		for i := range 20000 {
			id, err := tx.Create("P", engine.Fields{
				"email": value.MustText(fmt.Sprintf("e%d", i)),
				"age":   value.Int(int64(i % 90)),
				"city":  value.MustText(fmt.Sprintf("c%d", i%50)),
				"bio":   value.MustText(words[i%8] + " " + words[(i/8)%8] + fmt.Sprintf(" w%d", i%1000)),
			})
			if err != nil {
				return err
			}
			ids[i] = id
			if i%10 == 0 {
				if _, err := tx.Create("O", engine.Fields{"owner": value.Ref{Target: id}, "total": value.Int(int64(i))}); err != nil {
					return err
				}
			}
		}
		// Each person knows five others in their own city.
		for i, id := range ids {
			for k := range 5 {
				j := (i + 50*(k+1)) % len(ids)
				if _, err := tx.Relate(id, "knows", ids[j], engine.Fields{"since": value.Int(int64(2000 + (i+k)%25))}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	for _, c := range []struct {
		name, q string
		plain   bool
		limit   bool // also run every step to the end (/full)
	}{
		{"unique", `find P p | where p.email = "e777" | show p.age`, true, false},
		{"equal", `find P p | where p.age = 7 | show count()`, true, false},
		{"range", `find P p | where p.age >= 85 | show count()`, true, false},
		{"two_fields", `find P p | where p.city = "c3" and p.age < 10 | show count()`, true, false},
		{"search", `find P p | where search(p.bio, "w77 alpha") | show count()`, true, false},
		{"search_common", `find P p | where search(p.bio, "alpha") | show count()`, true, false},
		{"top", `find P p | sort p.age desc, p.email | limit 10 | show p.email`, true, false},
		{"scan", `find P p | where p.email ends with "77" | show count()`, true, false},
		{"join_one", `find P p, O o | where o.owner = p and p.email = "e7770" | show o.total`, false, false},
		{"join_many", `find P p, O o | where o.owner = p and p.age = 30 | show count()`, false, false},
		{"follow", `find P p | where p.city = "c3" | follow p ~knows~> P f | show count()`, false, false},
		{"follow_show", `find P p | where p.city = "c3" | follow p ~knows~> P f | show p.email, f.email, f.age`, false, false},
		{"follow_sum", `find P p | where p.city = "c3" | follow p ~knows k~> P f | group by f.age as a | show a, sum(k.since)`, false, false},
		{"search_limit", `find P p | where search(p.bio, "alpha") | limit 50 | show p.email`, false, true},
		{"scan_limit", `find P p | where p.email ends with "7" | limit 50 | show p.email`, false, true},
		{"follow_limit", `find P p | where p.city = "c3" | follow p ~knows~> P f | limit 20 | show f.email`, false, true},
		{"search_rank", `find P p | where search(p.bio, "alpha") | sort score(p.bio, "alpha") desc | limit 50 | show p.email`, false, true},
		{"search_rank_rare", `find P p | where search(p.bio, "w77 alpha") | sort score(p.bio, "w77 alpha") desc | limit 10 | show p.email`, false, true},
	} {
		st, err := lang.ParseStatement(c.q)
		if err != nil {
			b.Fatal(err)
		}
		for _, v := range []string{"", "/plain", "/full"} {
			if v == "/plain" && !c.plain || v == "/full" && !c.limit {
				continue
			}
			b.Run(c.name+v, func(b *testing.B) {
				for b.Loop() {
					tx := s.db.Begin(engine.TxOptions{User: "bench"})
					_, err := Exec(&Context{Tx: tx, NoPlanner: v == "/plain", NoStream: v == "/full", NoRank: v == "/full"}, st)
					tx.Rollback()
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
