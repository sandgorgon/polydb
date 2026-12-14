package lang

import "fmt"

// Budget is a statement's working memory, in bytes: the rows its steps
// hold (Hold) and the large values it loads (Load), checked against Max
// (spec/rhizome.md §4, Limits). One budget serves the executor and its
// evaluator. A nil *Budget, or Max ≤ 0, has no limit.
type Budget struct {
	Max          int64
	loaded, held int64
	reserved     int64 // Reserve
}

// NewBudget returns a budget of max bytes (≤ 0: no limit).
func NewBudget(max int64) *Budget { return &Budget{Max: max} }

// Used returns the bytes counted now.
func (b *Budget) Used() int64 {
	if b == nil {
		return 0
	}
	return b.loaded + b.held + b.reserved
}

// over reports whether n more bytes would pass Max.
func (b *Budget) over(n int64) bool {
	return b != nil && b.Max > 0 && b.loaded+b.held+b.reserved+n > b.Max
}

// Load counts n bytes of a large value loaded for the rest of the
// statement, or fails if that would pass Max.
func (b *Budget) Load(n int64) error {
	if b == nil {
		return nil
	}
	if b.over(n) {
		return fmt.Errorf("the statement would hold more than its limit of %d bytes (max_memory)", b.Max)
	}
	b.loaded += n
	return nil
}

// Hold sets the bytes the statement's rows hold now, or fails if that
// would pass Max.
func (b *Budget) Hold(n int64) error {
	if b == nil {
		return nil
	}
	if b.Max > 0 && b.loaded+b.reserved+n > b.Max {
		return fmt.Errorf("the statement's rows would take more than its limit of %d bytes (max_memory); add a limit, a narrower where, or raise max_memory", b.Max)
	}
	b.held = n
	return nil
}

// Reserve counts n bytes a step works with besides rows (a set of nodes
// visited, a join's table, running totals), until Release, or fails if
// that would pass Max.
func (b *Budget) Reserve(n int64) error {
	if b == nil {
		return nil
	}
	if b.over(n) {
		return fmt.Errorf("the statement would need more than its limit of %d bytes to work in (max_memory); add a narrower where, or raise max_memory", b.Max)
	}
	b.reserved += n
	return nil
}

// Release gives back n reserved bytes.
func (b *Budget) Release(n int64) {
	if b != nil {
		b.reserved -= n
	}
}

// Nest sets the rows held now aside, for a query run inside an expression
// that holds its own, until Unnest is called with what it returned.
func (b *Budget) Nest() int64 {
	if b == nil {
		return 0
	}
	n := b.held
	b.reserved += n
	b.held = 0
	return n
}

func (b *Budget) Unnest(n int64) {
	if b != nil {
		b.reserved -= n
		b.held = n
	}
}
