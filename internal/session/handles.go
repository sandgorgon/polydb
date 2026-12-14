package session

import (
	"maps"

	"github.com/sandgorgon/polydb/internal/query"
)

// handles are the handles bound in a session, or inside a transaction.
// Session.mu guards them.
//
// A session may hold very many and run requests at the same time, and
// each statement must see the handles as they were when it started. So
// statements share the map, and only binding a handle while another
// statement is reading copies it.
type handles struct {
	m       map[string]query.Handle
	readers int
}

func newHandles() *handles { return &handles{m: map[string]query.Handle{}} }

// with returns h with more handles bound, for the caller to keep in its
// place.
func (h *handles) with(bound map[string]query.Handle) *handles {
	if len(bound) == 0 {
		return h
	}
	if h.readers > 0 {
		h = &handles{m: maps.Clone(h.m)}
	}
	maps.Copy(h.m, bound)
	return h
}

// handleView is the handles a statement sees. It must be released, after
// which what it showed may change.
type handleView struct {
	s    *Session
	held []*handles // the first that has a name decides
}

// view returns a view of the session's handles as they are now, under
// those of t unless it's nil.
func (s *Session) view(t *Txn) *handleView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := &handleView{s: s}
	if t != nil {
		v.held = append(v.held, t.handles)
	}
	v.held = append(v.held, s.handles)
	for _, h := range v.held {
		h.readers++
	}
	return v
}

func (v *handleView) maps() []map[string]query.Handle {
	out := make([]map[string]query.Handle, len(v.held))
	for i, h := range v.held {
		out[i] = h.m
	}
	return out
}

// release ends the view. Releasing it again does nothing.
func (v *handleView) release() {
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	for _, h := range v.held {
		h.readers--
	}
	v.held = nil
}
