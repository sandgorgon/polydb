package engine

import (
	"bytes"
	"slices"

	"github.com/sandgorgon/polydb/internal/fulltext"
	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/value"
)

// TextSearch returns the entities whose field (one of a full-text
// index's fields) matches a search query, in ID order. It gives the
// same answer as matching the query against each entity's text.
func (tx *Tx) TextSearch(ix *model.Index, field string, q *fulltext.Query) ([]value.ID, error) {
	fieldNo, err := textField(ix, field)
	if err != nil {
		return nil, err
	}
	m, err := tx.textMatch(ix, fieldNo, q)
	if err != nil {
		return nil, err
	}
	return m.IDs, nil
}

// TextMatches are the entities matching a query and, for each of the
// query's positive items (fulltext.Query.Positive, in order), how often
// it occurs in each entity that holds it.
type TextMatches struct {
	IDs    []value.ID // in ID order
	Counts []map[value.ID]int
}

// TextMatch is TextSearch, keeping the counts TextRank needs.
func (tx *Tx) TextMatch(ix *model.Index, field string, q *fulltext.Query) (*TextMatches, error) {
	fieldNo, err := textField(ix, field)
	if err != nil {
		return nil, err
	}
	return tx.textMatch(ix, fieldNo, q)
}

func textField(ix *model.Index, field string) (int, error) {
	fieldNo := slices.IndexFunc(ix.Keys, func(k model.IndexKey) bool { return k.Field == field })
	if !ix.Text || fieldNo < 0 {
		return 0, errorf(CodeInternal, "index %s isn't a full-text index on %s", ix.Name, field)
	}
	return fieldNo, nil
}

func (tx *Tx) textMatch(ix *model.Index, fieldNo int, q *fulltext.Query) (*TextMatches, error) {
	var result map[value.ID]bool
	var exclude []map[value.ID]bool
	var counts []map[value.ID]int
	for _, c := range q.Clauses {
		set := map[value.ID]bool{}
		for _, it := range c.Any {
			got, err := tx.textItem(ix, fieldNo, it)
			if err != nil {
				return nil, err
			}
			if !c.Not {
				counts = append(counts, got)
			}
			for id := range got {
				set[id] = true
			}
		}
		switch {
		case c.Not:
			exclude = append(exclude, set)
		case result == nil:
			result = set
		default:
			for id := range result {
				if !set[id] {
					delete(result, id)
				}
			}
		}
	}
	out := make([]value.ID, 0, len(result))
	for id := range result {
		excluded := false
		for _, ex := range exclude {
			if ex[id] {
				excluded = true
				break
			}
		}
		if !excluded {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, func(a, b value.ID) int { return bytes.Compare(a[:], b[:]) })
	return &TextMatches{out, counts}, nil
}

// postings reads the positions of the words with a prefix (an exact word
// when exact) in one field, by entity.
func (tx *Tx) postings(ix *model.Index, fieldNo int, word string, exact bool) (map[value.ID][]int, error) {
	prefix := keys.TextPrefix(ix.ID, word)
	if exact {
		prefix = keys.TextWord(ix.ID, word)
	}
	out := map[value.ID][]int{}
	it := tx.t.Iter(storage.IterOptions{Lower: prefix, Upper: storage.PrefixEnd(prefix)})
	defer it.Close()
	for it.Next() {
		_, id, f, err := keys.ParseTextEntry(it.Key())
		if err != nil {
			return nil, wrap(CodeInternal, err)
		}
		if f != fieldNo {
			continue
		}
		ps, err := keys.DecodePositions(it.Value())
		if err != nil {
			return nil, wrap(CodeInternal, err)
		}
		out[id] = append(out[id], ps...)
	}
	return out, wrap(CodeInternal, it.Err())
}

// textItem returns, for each entity holding one query item, how often it
// occurs: a word or prefix per matching word, a phrase per place it
// starts.
func (tx *Tx) textItem(ix *model.Index, fieldNo int, it fulltext.Item) (map[value.ID]int, error) {
	first, err := tx.postings(ix, fieldNo, it.Words[0], !it.Prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[value.ID]int, len(first))
	if len(it.Words) == 1 {
		for id, ps := range first {
			out[id] = len(ps)
		}
		return out, nil
	}
	// A phrase: each later word at the next position.
	rest := make([]map[value.ID][]int, len(it.Words)-1)
	for i, w := range it.Words[1:] {
		if rest[i], err = tx.postings(ix, fieldNo, w, true); err != nil {
			return nil, err
		}
	}
	for id, starts := range first {
		n := fulltext.PhraseCount(starts, func(i, p int) bool { return slices.Contains(rest[i-1][id], p) }, len(it.Words))
		if n > 0 {
			out[id] = n
		}
	}
	return out, nil
}

// ===== Ranking =====

// Ranked is an entity a ranked search found, with its score.
type Ranked struct {
	ID    value.ID
	Score float64
}

// errNotScored is the error for score() on a full-text index built
// before 1.1, which doesn't store text lengths.
func errNotScored(ix *model.Index) error {
	return errorf(CodeUnsupported, "index %s was built before text lengths were stored, which score() needs: run `rebuild index %s` once", ix.Name, ix.Name)
}

// TextCorpus returns what scores need to know about an indexed field's
// texts: from the kind's statistics when they have it, otherwise
// counted from the index.
func (tx *Tx) TextCorpus(ix *model.Index, field string) (fulltext.Corpus, error) {
	fieldNo, err := textField(ix, field)
	if err != nil {
		return fulltext.Corpus{}, err
	}
	if !ix.Scored {
		return fulltext.Corpus{}, errNotScored(ix)
	}
	if k, ok := tx.Catalog().KindByID(ix.Kind); ok {
		s, err := tx.KindStats(k)
		if err != nil {
			return fulltext.Corpus{}, err
		}
		if s != nil {
			if c := s.Column(model.IndexKey{Field: field}); c != nil && c.HasWords && c.Present > 0 {
				return fulltext.Corpus{
					Docs:   float64(s.Entities) * float64(c.Present) / float64(max(s.Sampled, 1)),
					AvgLen: float64(c.Words) / float64(c.Present),
				}, nil
			}
		}
	}
	var docs, words int
	err = tx.textLengths(ix, fieldNo, func(_ value.ID, n int) error {
		docs++
		words += n
		return nil
	})
	if err != nil || docs == 0 {
		return fulltext.Corpus{}, err
	}
	return fulltext.Corpus{Docs: float64(docs), AvgLen: float64(words) / float64(docs)}, nil
}

// textLengths calls fn with every text length of one field, in ID order.
func (tx *Tx) textLengths(ix *model.Index, fieldNo int, fn func(id value.ID, n int) error) error {
	p := keys.TextLengths(ix.ID)
	it := tx.t.Iter(storage.IterOptions{Lower: p, Upper: storage.PrefixEnd(p)})
	defer it.Close()
	for it.Next() {
		_, id, f, err := keys.ParseTextEntry(it.Key())
		if err != nil {
			return wrap(CodeInternal, err)
		}
		if f != fieldNo {
			continue
		}
		n, err := keys.DecodeLength(it.Value())
		if err != nil {
			return wrap(CodeInternal, err)
		}
		if err := fn(id, n); err != nil {
			return err
		}
	}
	return wrap(CodeInternal, it.Err())
}

// TextDocFreqs returns how many texts of an indexed field hold each of
// q's positive items.
func (tx *Tx) TextDocFreqs(ix *model.Index, field string, q *fulltext.Query) ([]int, error) {
	fieldNo, err := textField(ix, field)
	if err != nil {
		return nil, err
	}
	var df []int
	for _, it := range q.Positive() {
		got, err := tx.textItem(ix, fieldNo, it)
		if err != nil {
			return nil, err
		}
		df = append(df, len(got))
	}
	return df, nil
}

// TextRank returns the entities matching q with their scores, in ID
// order, read from the index alone: no entity is loaded. m, if not nil,
// is what TextMatch found for q. The scorer is
// built from the corpus and the frequencies the postings give, and is
// returned so the same numbers score other rows. The scores are what
// the scorer's Score gives each entity's text.
func (tx *Tx) TextRank(ix *model.Index, field string, q *fulltext.Query, corpus fulltext.Corpus, m *TextMatches) ([]Ranked, *fulltext.Scorer, error) {
	fieldNo, err := textField(ix, field)
	if err != nil {
		return nil, nil, err
	}
	if !ix.Scored {
		return nil, nil, errNotScored(ix)
	}
	if m == nil {
		if m, err = tx.textMatch(ix, fieldNo, q); err != nil {
			return nil, nil, err
		}
	}
	ids, counts := m.IDs, m.Counts
	df := make([]int, len(counts))
	for i, c := range counts {
		df[i] = len(c)
	}
	sc := fulltext.NewScorer(q, corpus, df)
	out := make([]Ranked, len(ids))
	tf := make([]int, len(counts))
	score := func(i int, length int) {
		for j, c := range counts {
			tf[j] = c[ids[i]]
		}
		out[i] = Ranked{ids[i], sc.ScoreCounts(tf, length)}
	}
	// Lengths: a point read per match when they are few, else one pass
	// over the field's lengths.
	if float64(len(ids)) < corpus.Docs/10 {
		for i, id := range ids {
			b, ok, err := tx.get(keys.TextLength(ix.ID, id, fieldNo))
			if err != nil {
				return nil, nil, err
			}
			n := 0
			if ok {
				if n, err = keys.DecodeLength(b); err != nil {
					return nil, nil, wrap(CodeInternal, err)
				}
			}
			score(i, n)
		}
		return out, sc, nil
	}
	i := 0
	err = tx.textLengths(ix, fieldNo, func(id value.ID, n int) error {
		for i < len(ids) && bytes.Compare(ids[i][:], id[:]) < 0 {
			score(i, 0) // no length entry: only while the index builds
			i++
		}
		if i < len(ids) && ids[i] == id {
			score(i, n)
			i++
		}
		return nil
	})
	for ; i < len(ids); i++ {
		score(i, 0)
	}
	return out, sc, err
}
