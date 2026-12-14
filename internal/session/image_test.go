package session

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"math/rand/v2"
	"testing"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/value"
)

// The format and size of a large image come from its header, so reading
// them works with a memory limit far below the image's size; its data
// doesn't.
func TestLargeImageParts(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 400, 300))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range im.Pix {
		im.Pix[i] = byte(rng.Uint32())
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatal(err)
	}
	v, err := value.NewImage(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	s := lazySession(t, 64<<10)
	ctx := context.Background()
	if _, err := s.Exec(ctx, `define kind P { i: image }; create P { i: $i }`, map[string]value.Value{"i": v}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Exec(ctx, `find P p | where p.i.width > 100 | show p.i.format, p.i.width, p.i.height, exists(p.i.height)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rowsText(res[0]), `"png" 400 300 true`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if _, err := s.Exec(ctx, `find P p | show len(p.i.data)`, nil); execCode(err) != "limit" {
		t.Errorf("data over the memory limit: %v", err)
	}
}

// The warning about reaching only fields stays away when an entity
// matched, in either order, and never names a field the user can't see.
func TestFieldEndWarnings(t *testing.T) {
	eng, err := engine.Open(engine.Options{HistorySweep: -1, StatsRefresh: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	s := New(eng, security.AdminUser)
	defer s.Close()
	ctx := context.Background()
	if _, err := s.Exec(ctx, `create database d; use d;
		define kind A { n: text }; define kind Secret { s: text };
		create A @a { n: "a" }; create A @b { n: "b" }; create A @c { n: "c" };
		create Secret @s { s: "x" };
		relate @a ~both~> @b.n; relate @a ~both~> @c;
		relate @b ~both~> @c; relate @b ~both~> @a.n;
		relate @a ~hid~> @s.s;
		create user u password "long enough pw"; grant read on kind A to u`, nil); err != nil {
		t.Fatal(err)
	}
	u := New(eng, "u")
	defer u.Close()
	if _, err := u.Exec(ctx, `use d`, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		s    *Session
		q    string
		want int
	}{
		{s, `find A a | where a.n = "a" | follow a ~both~> y | show y.n`, 0},
		{s, `find A a | where a.n = "b" | follow a ~both~> y | show y.n`, 0},
		{s, `find A a | follow a ~hid~> y | show y`, 1},
		{s, `find A a | follow a ~hid~> A y | show y`, 0}, // a field of another kind
		{u, `find A a | follow a ~hid~> y | show y`, 0},
	} {
		res, err := c.s.Exec(ctx, c.q, nil)
		if err != nil {
			t.Errorf("%s: %v", c.q, err)
			continue
		}
		if got := res[0].Warnings; len(got) != c.want {
			t.Errorf("%s: warnings %v, want %d", c.q, got, c.want)
		}
	}
}
