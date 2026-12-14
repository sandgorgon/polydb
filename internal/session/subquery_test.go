package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/security"
)

// Queries in expressions keep to the statement's permissions, time limit,
// memory limit and point in time.
func TestSubqueryLimits(t *testing.T) {
	ctx := context.Background()
	eng := memEngine(t)
	mustExec(t, eng, "", `create database test; create user u password "passw0rd-long"`)
	mustExec(t, eng, "test", `
		define kind Open { name: text, pay: int history };
		define kind Secret { name: text, owner: ref<Open> };
		define relation holds from Open to Secret;
		create Open @a { name: "a", pay: 1 };
		create Secret @s { name: "s", owner: @a };
		relate @a ~holds~> @s;
		grant read on kind test.Open to u`)
	u := New(eng, "u")
	defer u.Close()
	fails := func(s *Session, q, want string) {
		t.Helper()
		_, err := s.Exec(ctx, q, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", q, err, want)
		}
	}
	gives := func(s *Session, q, want string) {
		t.Helper()
		res, err := s.Exec(ctx, q, nil)
		if err != nil {
			t.Errorf("%s: %v", q, err)
		} else if got := rowsText(res[len(res)-1]); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	gives(u, `use test; find Open o | show o.name`, "a")
	fails(u, `find Open o | where exists(find Secret s | where s.owner = o) | show o.name`, "permission")
	fails(u, `find Open o | show (find Secret s | show count())`, "permission")
	gives(u, `find Open o | show exists(o ~holds~> x)`, "false")

	s := New(eng, security.AdminUser)
	defer s.Close()
	gives(s, `use test; find Open o | show exists(o ~holds~> x)`, "true")
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	time.Sleep(5 * time.Millisecond)
	gives(s, `find Open o | update o set pay = 7; find Open o | show o.pay`, "7")
	gives(s, `find Open o | where o.pay > (find o as x as of t"`+at+`" | show x.pay) | show o.name`, "a")
	gives(s, `find Open o as of t"`+at+`" | show (find Open q | show max(q.pay))`, "1")
	fails(s, `find Open o as of t"`+at+`" | where exists(o ~holds~> x) | show o.name`, "no history")

	var b strings.Builder
	b.WriteString("begin;")
	for range 3000 {
		b.WriteString(`create Open { name: "some longer name here", pay: 1 };`)
	}
	gives(s, b.String()+"commit; find Open o | show count()", "3001")
	fails(s, `set timeout = 50ms; find Open o | where exists(find Open p, Open q | where p.pay + q.pay + o.pay < 0) | show o.name`, "timeout")
	fails(s, `set timeout = 60s; set max_memory = 100000; find Open o | where o.name in (find Open q | show q.name ++ "x") | show o.name`, "max_memory")
}
