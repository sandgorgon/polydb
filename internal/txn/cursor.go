package txn

import (
	"bytes"

	"github.com/sandgorgon/polydb/internal/storage"
)

// Cursor reads single keys, as Txn.Get does, faster when they come in
// ascending order and close together: a scan that reads the same field
// of one entity after another. After a few ascending reads it walks an
// iterator over the snapshot instead of looking every key up from the
// top. Reads that turn out to be far apart go back to lookups, for
// longer each time, so a cursor is never much slower than Get.
//
// A Cursor belongs to its transaction, which closes it, and sees the
// transaction's writes.
type Cursor struct {
	t      *Txn
	last   []byte // the last key read
	streak int    // ascending reads since the last jump
	wait   int    // ascending reads needed before walking
	found  int    // keys the current walk found
	it     storage.Iterator
	ok     bool // it is at an entry, at or after last
}

const (
	cursorStart   = 8    // ascending reads before the first walk
	cursorMaxWait = 4096 // and at most, after walks that didn't pay
	cursorSkip    = 24   // entries a walk passes over before giving up
)

// Cursor returns a new cursor, open until the transaction ends.
func (t *Txn) Cursor() *Cursor {
	c := &Cursor{t: t, wait: cursorStart}
	t.cursors = append(t.cursors, c)
	return c
}

// Get reads key, seeing the transaction's own writes.
func (c *Cursor) Get(key []byte) ([]byte, bool, error) {
	t := c.t
	if t.done {
		return nil, false, ErrDone
	}
	if _, ok := t.writes[string(key)]; ok || t.rangeDeleted(key) {
		return t.Get(key)
	}
	ascending := bytes.Compare(key, c.last) > 0
	c.last = append(c.last[:0], key...)
	if !ascending {
		c.close()
		c.streak = 0
		return t.snap.Get(key)
	}
	if c.streak++; c.streak < c.wait {
		return t.snap.Get(key)
	}
	if c.it == nil {
		c.it = t.snap.Iter(storage.IterOptions{Lower: bytes.Clone(key), Upper: storage.PrefixEnd(key[:1])})
		c.ok = c.it.Next()
		c.found = 0
	}
	for n := 0; c.ok; n++ {
		switch bytes.Compare(c.it.Key(), key) {
		case 0:
			if c.found++; c.found == 4*cursorStart {
				c.wait = cursorStart // walking pays again
			}
			return c.it.Value(), true, nil
		case 1:
			return nil, false, nil
		}
		if n == cursorSkip {
			c.close()
			c.streak, c.wait = 0, min(2*c.wait, cursorMaxWait)
			return t.snap.Get(key)
		}
		c.ok = c.it.Next()
	}
	return nil, false, c.it.Err()
}

func (c *Cursor) close() {
	if c.it != nil {
		c.it.Close()
		c.it, c.ok = nil, false
	}
}

// closeCursors closes the transaction's cursors before its snapshot is
// released.
func (t *Txn) closeCursors() {
	for _, c := range t.cursors {
		c.close()
	}
	t.cursors = nil
}
