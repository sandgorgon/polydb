package session

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/value"
)

// Many sessions changing the same data, each statement on its own, never
// see a conflict, and nothing is lost or done twice, also while the
// kinds they use change.
func TestContention(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	opts := engine.Options{Dir: dir, HistorySweep: -1, ItemThreshold: 50}
	eng, err := engine.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { eng.Close() }()
	open := func() *Session {
		s := New(eng, security.AdminUser)
		t.Cleanup(s.Close)
		if _, err := s.Exec(ctx, "use d", nil); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := New(eng, security.AdminUser)
	defer first.Close()
	const tasks, workers, pushes = 600, 12, 40
	setup := `create database d; use d;
		define kind C { name: text unique, n: int, q: queue.fifo<int> };
		define kind T { n: int, status: text, who: int? };
		define index t_status on T(status);
		create C { name: "c", n: 0, q: [] };`
	if _, err := first.Exec(ctx, setup, nil); err != nil {
		t.Fatal(err)
	}
	for i := range tasks {
		if _, err := first.Exec(ctx, fmt.Sprintf(`create T { n: %d, status: "pending" }`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var popped sync.Map
	var pops atomic.Int64
	for w := range workers {
		s := open()
		exec := func(src string, args ...any) []value.Value {
			res, err := s.Exec(ctx, fmt.Sprintf(src, args...), nil)
			if err != nil {
				t.Errorf("%s: %v", src, err)
				return nil
			}
			var out []value.Value
			for _, row := range res[0].Rows {
				v, _ := row[0].(value.Value)
				out = append(out, v)
			}
			return out
		}
		wg.Go(func() {
			for i := range pushes {
				exec(`find C c | push c.q %d`, w*pushes+i)
				exec(`find C c | update c set n += 1`)
				wait := ""
				if i%3 == 0 {
					wait = " wait 5s"
				}
				for _, v := range exec(`find C c | pop c.q%s as v | show v`, wait) {
					if v == nil || value.IsNull(v) {
						continue
					}
					if _, dup := popped.LoadOrStore(v.String(), w); dup {
						t.Errorf("%v popped twice", v)
					}
					pops.Add(1)
				}
			}
			for range tasks / workers {
				exec(`find T t | where t.status = "pending" | limit 1 | update t set status = "claimed", who = %d`, w)
			}
		})
	}
	definer := open()
	stop := make(chan struct{})
	var defs sync.WaitGroup
	defs.Go(func() {
		for i := 0; ; {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Millisecond):
			}
			src := "alter kind T add extra: int?"
			if i%2 == 1 {
				src = "alter kind T drop extra"
			}
			if _, err := definer.Exec(ctx, src, nil); err == nil {
				i++
			} else if err.(*Error).Code != "conflict" {
				t.Errorf("%s: %v", src, err)
			}
		}
	})
	wg.Wait()
	close(stop)
	defs.Wait()

	check := func(src, want string) {
		t.Helper()
		res, err := first.Exec(ctx, src, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(res[0].Rows); got != want {
			t.Errorf("%s: %s, want %s", src, got, want)
		}
	}
	verify := func() {
		t.Helper()
		check(`find C c | show c.n, len(c.q)`, fmt.Sprintf("[[%d %d]]", workers*pushes, workers*pushes-int(pops.Load())))
		// Every task was claimed, and by exactly one worker each time.
		check(`find T t | where t.status = "pending" | show count()`, "[[0]]")
		check(`find T t | group by t.who as w | having count() != 50 | show w, count()`, "[]")
		db, err := eng.Database("d")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.VerifyIndexes(); err != nil {
			t.Error(err)
		}
	}
	verify()
	first.Close()
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	if eng, err = engine.Open(opts); err != nil {
		t.Fatal(err)
	}
	first = open()
	verify()
}

// Sessions that upsert the same keys at once make one entity each, and
// every change counts.
func TestUpsertContention(t *testing.T) {
	ctx := context.Background()
	eng, err := engine.Open(engine.Options{Dir: t.TempDir(), HistorySweep: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	first := New(eng, security.AdminUser)
	defer first.Close()
	setup := `create database d; use d; define kind K { key: text unique, n: int };`
	if _, err := first.Exec(ctx, setup, nil); err != nil {
		t.Fatal(err)
	}
	const workers, times, distinct = 10, 60, 7
	var created atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		s := New(eng, security.AdminUser)
		defer s.Close()
		if _, err := s.Exec(ctx, "use d", nil); err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			for i := range times {
				res, err := s.Exec(ctx, fmt.Sprintf(`upsert K on key { key: "k%d", n: 1 } update set n += 1`, (w+i)%distinct), nil)
				if err != nil {
					t.Error(err)
					return
				}
				if res[0].Rows[0][1].(value.Value) == value.Bool(true) {
					created.Add(1)
				}
			}
		})
	}
	wg.Wait()
	res, err := first.Exec(ctx, `find K k | show count(), sum(k.n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res[0].Rows), fmt.Sprintf("[[%d %d]]", distinct, workers*times); got != want || created.Load() != distinct {
		t.Errorf("got %s with %d created, want %s", got, created.Load(), want)
	}
}

// On a busy machine every run of a statement may be a long one. They
// still take turns rather than fail.
func TestContentionLongRuns(t *testing.T) {
	old := retryQuick
	retryQuick = 0
	defer func() { retryQuick = old }()
	eng := memEngine(t)
	mustExec(t, eng, "", `create database test`)
	mustExec(t, eng, "test", `define kind C { n: int }; create C { n: 0 }`)
	const workers, adds = 8, 50
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range adds {
				if err := execAs(t, eng, security.AdminUser, "test", `find C c | update c set n += 1`); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if got, want := rowsOf(t, eng, "test", `find C c | show c.n`), fmt.Sprint(workers*adds); !strings.Contains(got, want) {
		t.Errorf("counted %s, want %s", got, want)
	}
}
