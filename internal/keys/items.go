package keys

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/sandgorgon/polydb/value"
)

// Large queues, sets and maps are stored item by item (spec/types.md
// §13.2): the field's record holds an Items in place of the value, and
// each item has a key of its own:
//
//	0x15 item   0x15 items-id item-key → the item
//
// The item key sorts items in the collection's own order:
//
//	fifo, lifo, ring   8 bytes: a sequence number, lowest popped first
//	priority           8 bytes: the priority, so that the next to pop is
//	                   lowest; then 8 bytes: a sequence number
//	set                the element's key encoding (value.Key)
//	map                the key's key encoding
//
// The record is the item's value encoding; for a map, its key's and then
// its value's.

// PrefixItem is the key prefix of collection items.
const PrefixItem = 0x15

// Items stands for a queue, set or map whose items are stored one by one.
// Only field records hold one.
type Items struct {
	Of    value.Code
	ID    value.ID // names the items; a collection written anew gets a new one
	Count int
	Bytes int64 // the size of the item records

	// For queues. The sequence numbers in use are in [Lo, Hi).
	Lo, Hi   uint64
	Limit    int
	LowFirst bool
	// Head is a key at or before a priority queue's first item, which
	// lets a pop start after the items popped before it.
	Head string
}

// seqStart leaves room on both sides: a lifo grows downwards.
const seqStart = 1 << 62

// NewItems returns an empty collection.
func NewItems(of value.Code, id value.ID) Items {
	return Items{Of: of, ID: id, Lo: seqStart, Hi: seqStart}
}

// Code returns the type of the collection it stands for.
func (it Items) Code() value.Code { return it.Of }

func (it Items) String() string { return fmt.Sprintf("<%s of %d items>", it.Of, it.Count) }

// QueueType returns the type of the queue it stands for, with items of
// any type.
func (it Items) QueueType() *value.Type {
	return &value.Type{Code: it.Of, Elem: value.TypeAny, N: it.Limit, LowFirst: it.LowFirst}
}

// ItemPrefix returns the prefix of a collection's items.
func ItemPrefix(id value.ID) []byte { return key(PrefixItem, id) }

// Item returns the key of one item.
func Item(id value.ID, itemKey []byte) []byte { return append(ItemPrefix(id), itemKey...) }

// ItemKey returns the item key in a key made by Item.
func ItemKey(k []byte) []byte { return k[1+idLen:] }

// SeqKey returns the item key of a fifo, lifo or ring item.
func SeqKey(seq uint64) []byte { return binary.BigEndian.AppendUint64(nil, seq) }

// PriorityKey returns the item key of a priority queue's item.
func (it Items) PriorityKey(prio int64, seq uint64) []byte {
	p := uint64(prio) ^ 1<<63
	if !it.LowFirst {
		p = ^p
	}
	return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, p), seq)
}

// Priority returns the priority in an item key made by PriorityKey.
func (it Items) Priority(itemKey []byte) (int64, error) {
	if len(itemKey) != 16 {
		return 0, fmt.Errorf("keys: malformed priority item key %x", itemKey)
	}
	p := binary.BigEndian.Uint64(itemKey)
	if !it.LowFirst {
		p = ^p
	}
	return int64(p ^ 1<<63), nil
}

func (it Items) encode() value.Value {
	return must(value.NewList(value.Int(it.Of), it.ID, value.Int(it.Count), value.Int(it.Bytes),
		value.Int(it.Lo), value.Int(it.Hi), value.Int(it.Limit), value.Bool(it.LowFirst),
		must(value.NewBytes([]byte(it.Head), ""))))
}

func decodeItems(v value.Value) (Items, error) {
	l, ok := v.(value.List)
	if !ok || l.Len() != 9 {
		return Items{}, errors.New("keys: collection record is not a list of 9")
	}
	r := &reader{what: "collection", vs: l.Values()}
	it := Items{Of: value.Code(get[value.Int](r)), ID: get[value.ID](r), Count: int(get[value.Int](r)), Bytes: int64(get[value.Int](r))}
	it.Lo, it.Hi = uint64(get[value.Int](r)), uint64(get[value.Int](r))
	it.Limit, it.LowFirst = int(get[value.Int](r)), bool(get[value.Bool](r))
	it.Head = string(get[value.Bytes](r).Go())
	if r.err != nil {
		return Items{}, r.err
	}
	if it.Of != value.CodeSet && it.Of != value.CodeMap && !it.Of.IsQueue() {
		return Items{}, fmt.Errorf("keys: a %s isn't stored item by item", it.Of)
	}
	return it, nil
}
