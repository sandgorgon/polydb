package session

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/internal/query"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/value"
)

// A statement's cost doesn't grow with the number of handles the session
// holds, in a transaction or out of one.
func TestManyHandlesCost(t *testing.T) {
	s := New(memEngine(t), security.AdminUser)
	defer s.Close()
	run := func(src string) {
		t.Helper()
		if _, err := s.Exec(context.Background(), src, nil); err != nil {
			t.Fatal(err)
		}
	}
	run(`create database test; use test; define kind K { n: int }; create K @a { n: 1 }; create K @b { n: 2 }`)
	for i := range 50000 {
		s.handles.m[fmt.Sprint("h", i)] = s.handles.m["a"]
	}
	cost := func(src string) int64 {
		return testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				run(src)
			}
		}).AllocedBytesPerOp()
	}
	// Copying the handles takes several MB.
	const limit = 200 << 10
	if n := cost(`relate @a ~x~> @h7`); n > limit {
		t.Errorf("a statement allocated %d bytes", n)
	}
	if n := cost(`create K @c { n: 3 }`); n > limit {
		t.Errorf("a statement that binds a handle allocated %d bytes", n)
	}
	run(`begin`)
	if n := cost(`create K @d { n: 4 }`); n > limit {
		t.Errorf("a statement in a transaction allocated %d bytes", n)
	}
	run(`commit`)
	if n := len(s.Handles()); n != 50004 {
		t.Errorf("%d handles, want 50004", n)
	}
	if s.handles.readers != 0 {
		t.Errorf("%d views weren't released", s.handles.readers)
	}
}

// A view keeps showing the handles as they were, whatever is bound since.
func TestHandleViews(t *testing.T) {
	s := &Session{handles: newHandles()}
	h := func(n byte) query.Handle { return query.Handle{ID: value.ID{n}} }
	bind := func(name string, n byte) { s.handles = s.handles.with(map[string]query.Handle{name: h(n)}) }
	get := func(v *handleView, name string) query.Handle {
		got, _ := (&query.Context{Outer: v.maps()}).Handle(name)
		return got
	}
	bind("x", 1)
	txn := &Txn{handles: newHandles()}
	txn.handles = txn.handles.with(map[string]query.Handle{"x": h(9)})
	a, inTxn := s.view(nil), s.view(txn)
	bind("x", 2)
	bind("y", 3)
	b := s.view(nil)
	same := s.handles
	a.release()
	a.release() // counts once
	bind("x", 4)
	if s.handles == same {
		t.Error("a map being read was changed")
	}
	if get(inTxn, "x") != h(9) || get(inTxn, "y") != (query.Handle{}) {
		t.Error("the transaction's view changed")
	}
	if get(b, "x") != h(2) || get(b, "y") != h(3) {
		t.Error("the session's view changed")
	}
	b.release()
	inTxn.release()
	same = s.handles
	bind("x", 5)
	if s.handles != same {
		t.Error("the map was copied with nobody reading it")
	}
	if txn.handles.readers != 0 || s.handles.readers != 0 {
		t.Error("readers are left")
	}
}

// What statements bind, and what happens to it when they or their
// transaction fail, seen from later statements.
func TestHandleScopes(t *testing.T) {
	s := New(memEngine(t), security.AdminUser)
	defer s.Close()
	ctx := context.Background()
	run := func(src string) error { _, err := s.Exec(ctx, src, nil); return err }
	want := func(src string) {
		t.Helper()
		res, err := s.Exec(ctx, `find K k | where k = @a | show k.n`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(res[0].Rows); got != "[["+src+"]]" {
			t.Errorf("@a is %s, want %s", got, src)
		}
	}
	if err := run(`create database test; use test; define kind K { n: int }; create K @a { n: 1 }`); err != nil {
		t.Fatal(err)
	}
	want("1")
	run(`explain create K @a { n: 2 }`)
	want("1")
	if err := run(`find K k | infer k ~x~> k`); err == nil {
		t.Error("no error")
	}
	run(`begin; create K @a { n: 3 }; create K @only { n: 0 }`)
	want("3")
	run(`rollback`)
	want("1")
	if err := run(`describe @only`); err == nil || !strings.Contains(err.Error(), "no handle") {
		t.Errorf("a rolled back handle: %v", err)
	}
	if err := run(`describe @aa`); err == nil || !strings.Contains(err.Error(), "@a?") {
		t.Errorf("no suggestion from the session's handles: %v", err)
	}
	run(`begin; create K @a { n: 4 }; commit`)
	want("4")
	run(`create database other; use other`)
	if len(s.Handles()) != 0 {
		t.Error("handles outlived their database")
	}
}

// Requests of one session that bind and read at the same time (run it
// with -race).
func TestHandlesConcurrent(t *testing.T) {
	s := New(memEngine(t), security.AdminUser)
	defer s.Close()
	ctx := context.Background()
	if _, err := s.Exec(ctx, `create database test; use test; define kind K { w: int, n: int }; define relation made from K to K; create K @shared { w: 0, n: 0 }`, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for n := range 40 {
				r, err := s.Request(nil)
				if err != nil {
					t.Error(err)
					return
				}
				src := []string{fmt.Sprintf(`create K @h%d_%d { w: %d, n: %d }`, w, n, w, n), fmt.Sprintf(`relate @shared ~made~> @h%d_%d`, w, n)}
				if n%2 == 0 {
					src = append(append([]string{"begin"}, src...), "commit")
				}
				for _, q := range src {
					st, err := lang.ParseStatement(q)
					if err == nil {
						_, err = r.Exec(ctx, st, nil)
					}
					if err != nil {
						t.Errorf("%s: %v", q, err)
					}
				}
				r.Close()
			}
		})
	}
	wg.Wait()
	names := s.Handles()
	seen := map[value.ID]bool{}
	for h := range maps.Values(names) {
		seen[h.ID] = true
	}
	if len(names) != 321 || len(seen) != 321 || s.handles.readers != 0 {
		t.Errorf("%d handles of %d entities, %d readers left", len(names), len(seen), s.handles.readers)
	}
}
