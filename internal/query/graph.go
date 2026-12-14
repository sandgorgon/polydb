package query

import (
	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/lang"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/security"
	"github.com/sandgorgon/polydb/value"
)

// graph implements lang.Graph on a transaction. What a statement reads
// is cached for the statement, up to cacheLimit entries of each kind;
// writes reset the caches.
//
// Fields are read one at a time, so a query that reads two fields of
// each of many entities reads those two, not every field. The first read
// of an entity notes only its kind (seen), which keeps a scan reading one
// field of each entity as cheap as it can be; from the second, the fields
// read are kept (parts). An entity is loaded whole when something needs
// all of it (showing the entity, its metadata) or once a query has read
// partLimit of its fields.
//
// Relations a follow binds to a variable are kept for the whole
// statement (rels), so reading their properties in later steps (a sort,
// a sum after a group) doesn't load them again. Rows refer to them, so
// they count with the rows against the statement's memory (relBytes),
// rather than being dropped at cacheLimit while rows still need them.
type graph struct {
	tx       *engine.Tx
	ents     map[value.ID]*engine.Entity
	seen     map[value.ID]*model.Kind // entities read once, and their kinds
	last     lastField                // the field read on that first visit
	parts    map[value.ID]part
	rels     map[value.ID]*model.Relation
	relBytes int64
	hidden   map[value.ID]bool // entities the user can't read
	access   Access
	scoring  scoring

	// bound is the entity a plan bound last, and its kind: one the user
	// may read, so the first field read needn't look the entity up.
	bound     value.ID
	boundKind *model.Kind
}

// part is what has been read of an entity one field at a time: its kind
// and those fields' values (nil when absent). The first field is kept
// inline: most entities a query revisits have only a field or two read.
type part struct {
	kind *model.Kind
	name string // the first field read; "" when none yet
	v    value.Value
	more map[string]value.Value
}

func (p *part) get(name string) (value.Value, bool) {
	if p.name == name && name != "" {
		return p.v, true
	}
	v, ok := p.more[name]
	return v, ok
}

func (p *part) put(name string, v value.Value) {
	if p.name == "" {
		p.name, p.v = name, v
		return
	}
	if p.more == nil {
		p.more = map[string]value.Value{}
	}
	p.more[name] = v
}

// fields counts the fields read.
func (p *part) fields() int {
	if p.name == "" {
		return 0
	}
	return 1 + len(p.more)
}

// lastField is the field a first visit read, so that reading it again (two
// conditions on one field) costs nothing.
type lastField struct {
	id   value.ID
	name string
	v    value.Value
}

// cacheLimit bounds the entities and relations a statement keeps cached,
// so a scan over a large kind doesn't hold all of it.
const cacheLimit = 16384

// partLimit is how many fields are read one at a time from an entity
// before loading it whole is cheaper.
const partLimit = 4

func (g *graph) reset() {
	clear(g.ents)
	clear(g.seen)
	g.last = lastField{}
	clear(g.parts)
	clear(g.rels)
	g.relBytes = 0
	clear(g.hidden)
	g.boundKind = nil
}

// relation reads a relation, from the cache when a follow bound it.
func (g *graph) relation(id value.ID) (*model.Relation, error) {
	if r, ok := g.rels[id]; ok {
		return r, nil
	}
	return g.tx.Relation(id)
}

// keepRelation keeps a relation a follow bound to a variable.
func (g *graph) keepRelation(r *model.Relation) {
	if _, ok := g.rels[r.ID]; ok {
		return
	}
	if g.rels == nil {
		g.rels = map[value.ID]*model.Relation{}
	}
	g.rels[r.ID] = r
	g.relBytes += relationBytes + valueSize(r.Props)
}

// markSeen notes an entity read once, with its kind.
func (g *graph) markSeen(id value.ID, k *model.Kind) {
	if g.seen == nil || len(g.seen) >= cacheLimit {
		g.seen = map[value.ID]*model.Kind{}
	}
	g.seen[id] = k
}

// keepPart caches what has been read of an entity.
func (g *graph) keepPart(id value.ID, p part) {
	if g.parts == nil || len(g.parts) >= cacheLimit {
		g.parts = map[value.ID]part{}
	}
	g.parts[id] = p
}

// entity loads an entity, or reports false if id isn't one or is of a
// kind the user can't read.
func (g *graph) entity(id value.ID) (*engine.Entity, bool, error) {
	if e, ok := g.ents[id]; ok {
		return e, true, nil
	}
	if g.hidden[id] {
		return nil, false, nil
	}
	n, ok, err := g.tx.Exists(id)
	if err != nil || !ok || n != model.NodeEntity {
		return nil, false, err
	}
	e, err := g.tx.Get(id)
	if err != nil {
		return nil, false, err
	}
	if g.access != nil && !g.access.Can(security.Read, e.Kind) {
		g.hide(id)
		return nil, false, nil
	}
	if len(g.ents) >= cacheLimit {
		clear(g.ents)
	}
	g.ents[id] = e
	return e, true, nil
}

// kindOf reports an entity's kind (nil for kindless) without loading its
// fields, or false if id isn't an entity or is of a kind the user can't
// read: what a pattern node needs to accept the node a follow reached.
func (g *graph) kindOf(id value.ID) (*model.Kind, bool, error) {
	if e, ok := g.ents[id]; ok {
		return e.Kind, true, nil
	}
	if p, ok := g.parts[id]; ok {
		return p.kind, true, nil
	}
	if k, ok := g.seen[id]; ok {
		return k, true, nil
	}
	if g.hidden[id] {
		return nil, false, nil
	}
	k, ok, err := g.tx.EntityKind(id)
	if err != nil || !ok {
		return nil, false, err
	}
	if g.access != nil && !g.access.Can(security.Read, k) {
		g.hide(id)
		return nil, false, nil
	}
	g.markSeen(id, k)
	return k, true, nil
}

// head reads an entity's kind and metadata, without its fields unless
// they are loaded already; false if id isn't an entity, or is of a kind
// the user can't read.
func (g *graph) head(id value.ID) (*engine.Entity, bool, error) {
	if e, ok := g.ents[id]; ok {
		return e, true, nil
	}
	if _, ok, err := g.kindOf(id); err != nil || !ok {
		return nil, false, err
	}
	e, err := g.tx.EntityHead(id)
	return e, err == nil, err
}

func (g *graph) hide(id value.ID) {
	if len(g.hidden) >= cacheLimit {
		clear(g.hidden)
	}
	g.hidden[id] = true
}

func (g *graph) Field(id value.ID, name string) (value.Value, bool, error) {
	if e, ok := g.ents[id]; ok {
		f, ok := e.Field(name)
		if !ok || f.Value == nil {
			return value.Null, false, nil
		}
		return f.Value, true, nil
	}
	if g.hidden[id] {
		return value.Null, false, nil
	}
	found := func(v value.Value) (value.Value, bool, error) {
		if v == nil {
			return value.Null, false, nil
		}
		return v, true, nil
	}
	if g.last.id == id && g.last.name == name {
		return found(g.last.v) // the same field again, as in p.n >= $a and p.n < $b
	}
	if p, ok := g.parts[id]; ok {
		if v, ok := p.get(name); ok {
			return found(v)
		}
		if p.fields() >= partLimit {
			// Many fields of this entity: load it whole.
			delete(g.parts, id)
			e, ok, err := g.entity(id)
			if err != nil || !ok {
				return value.Null, false, err
			}
			f, ok := e.Field(name)
			if !ok {
				return value.Null, false, nil
			}
			return found(f.Value)
		}
		v, err := g.tx.FieldValue(id, p.kind, name)
		if err != nil {
			return nil, false, err
		}
		p.put(name, v)
		g.parts[id] = p // parts holds values: store the update
		return found(v)
	}
	if k, ok := g.seen[id]; ok {
		// The second visit: keep the fields read from now on.
		v, err := g.tx.FieldValue(id, k, name)
		if err != nil {
			return nil, false, err
		}
		g.keepPart(id, part{kind: k, name: name, v: v})
		return found(v)
	}
	if rel, ok := g.rels[id]; ok {
		v, ok := rel.Props.Get(value.MustText(name))
		if !ok {
			return value.Null, false, nil
		}
		return v, true, nil
	}
	if g.boundKind != nil && g.bound == id {
		v, err := g.tx.FieldValue(id, g.boundKind, name)
		if err != nil {
			return nil, false, err
		}
		g.markSeen(id, g.boundKind)
		g.last = lastField{id: id, name: name, v: v}
		return found(v)
	}
	kind, v, isEntity, err := g.tx.EntityField(id, name)
	if err != nil {
		return nil, false, err
	}
	if isEntity {
		if g.access != nil && !g.access.Can(security.Read, kind) {
			g.hide(id)
			return value.Null, false, nil
		}
		g.markSeen(id, kind)
		g.last = lastField{id: id, name: name, v: v}
		return found(v)
	}
	if n, ok, err := g.tx.Exists(id); err != nil || !ok || n != model.NodeRelation {
		return value.Null, false, err
	}
	rel, err := g.relation(id)
	if err != nil {
		return nil, false, err
	}
	v, ok := rel.Props.Get(value.MustText(name))
	if !ok {
		return value.Null, false, nil
	}
	return v, true, nil
}

// FieldItems implements lang.ItemsGraph. When the field isn't stored item
// by item, its value is kept for the Field call that follows.
func (g *graph) FieldItems(id value.ID, name string) (lang.Items, error) {
	if _, ok := g.ents[id]; ok || g.hidden[id] || g.last.id == id && g.last.name == name {
		return nil, nil // Field has it
	}
	if p, ok := g.parts[id]; ok {
		if _, ok := p.get(name); ok {
			return nil, nil
		}
	}
	if _, ok := g.rels[id]; ok {
		return nil, nil
	}
	kind, v, items, isEntity, err := g.tx.EntityItems(id, name)
	if err != nil || !isEntity {
		return nil, err
	}
	if g.access != nil && !g.access.Can(security.Read, kind) {
		g.hide(id)
		return nil, nil
	}
	if items != nil {
		return items, nil
	}
	g.last = lastField{id: id, name: name, v: v}
	return nil, nil
}

// DatabaseMeta reads metadata of the transaction's database.
func (g *graph) DatabaseMeta(name string) (value.Value, error) {
	if name == "name" {
		return value.MustText(g.tx.DatabaseName()), nil
	}
	m, err := g.tx.DatabaseMeta()
	if err != nil {
		return nil, err
	}
	switch name {
	case "created":
		return m.Created, nil
	case "owner", "doc":
		s := m.Owner
		if name == "doc" {
			s = m.Doc
		}
		if s == "" {
			return value.Null, nil
		}
		return value.NewText(s)
	case "labels":
		return m.Labels, nil
	case "props":
		return m.Props, nil
	}
	return value.Null, nil
}

func (g *graph) FieldMeta(id value.ID, field, name string) (value.Value, bool, error) {
	e, ok, err := g.entity(id)
	if err != nil || !ok {
		return value.Null, false, err
	}
	f, ok := e.Field(field)
	if !ok {
		return value.Null, false, nil
	}
	def := e.Def(f)
	switch name {
	case "id":
		return f.ID, true, nil
	case "name":
		return value.MustText(f.Name), true, nil
	case "doc":
		return value.MustText(def.Doc), true, nil
	case "type":
		return value.MustText(def.Type.String()), true, nil
	case "declared":
		return value.Bool(f.Declared), true, nil
	}
	return value.Null, false, nil
}

func (g *graph) Meta(id value.ID, name string) (value.Value, error) {
	if name == "id" || name == "kind" {
		// Known without loading the entity's fields.
		if k, ok, err := g.kindOf(id); err != nil {
			return nil, err
		} else if ok {
			if name == "id" {
				return id, nil
			}
			if k == nil {
				return value.Null, nil
			}
			return value.MustText(k.Name), nil
		}
	}
	e, ok, err := g.head(id)
	if err != nil {
		return nil, err
	}
	if ok {
		m := e.Meta
		switch name {
		case "id":
			return e.ID, nil
		case "kind":
			if e.Kind == nil {
				return value.Null, nil
			}
			return value.MustText(e.Kind.Name), nil
		case "created":
			return m.Created, nil
		case "updated":
			return m.Updated, nil
		case "version":
			return value.Int(int64(m.Version)), nil
		case "labels":
			return m.Labels, nil
		case "owner":
			return value.MustText(m.Owner), nil
		case "props":
			return m.Props, nil
		}
		return value.Null, nil
	}
	n, ok, err := g.tx.Exists(id)
	if err != nil || !ok {
		return value.Null, err
	}
	switch n {
	case model.NodeRelation:
		rel, err := g.relation(id)
		if err != nil {
			return nil, err
		}
		switch name {
		case "id":
			return rel.ID, nil
		case "type":
			if rt, ok := g.tx.Catalog().RelationTypeByID(rel.Type); ok {
				return value.MustText(rt.Name), nil
			}
		case "from":
			return rel.From, nil
		case "to":
			return rel.To, nil
		case "rule":
			if r, ok := g.tx.Catalog().RuleByID(rel.Rule); ok {
				return value.MustText(r.Name), nil
			}
		}
	case model.NodeField:
		f, err := g.tx.FieldByID(id)
		if err != nil {
			return nil, err
		}
		switch name {
		case "id":
			return f.ID, nil
		case "name":
			return value.MustText(f.Name), nil
		case "declared":
			return value.Bool(f.Declared), nil
		}
	}
	return value.Null, nil
}

func (g *graph) Degree(id value.ID, typ, dir string) (int, error) {
	d := engine.Both
	switch dir {
	case "out":
		d = engine.Out
	case "in":
		d = engine.In
	}
	rels, err := g.tx.Relations(id, d, typ)
	if err != nil || g.access == nil {
		return len(rels), err
	}
	// Count only relations whose other end the user can see.
	n := 0
	for _, r := range rels {
		other := r.To
		if r.To == id {
			other = r.From
		}
		if visible, err := g.visible(other); err != nil {
			return 0, err
		} else if visible {
			n++
		}
	}
	return n, nil
}

// visible reports whether the user can see a node: an entity of a
// readable kind, or a field of one. Relations count as visible.
func (g *graph) visible(id value.ID) (bool, error) {
	n, ok, err := g.tx.Exists(id)
	if err != nil || !ok {
		return false, err
	}
	switch n {
	case model.NodeField:
		if id, err = g.tx.NodeEntity(id); err != nil {
			return false, err
		}
	case model.NodeRelation:
		return true, nil
	}
	_, ok, err = g.kindOf(id)
	return ok, err
}

func (g *graph) Format(name string) (value.Format, bool) { return g.tx.Catalog().Format(name) }
