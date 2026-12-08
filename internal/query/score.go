package query

import (
	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/fulltext"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/value"
)

// Scoring (score(), spec/rhizome.md §8.7). A statement builds one scorer
// per index, field and query, and uses it for every row, so the ranked
// top-N path (rankTop) and score() on a row give identical numbers.

type scorerKey struct {
	ix    value.ID
	field string
	query string
}

type corpusKey struct {
	ix    value.ID
	field string
}

// scoring holds a statement's scorers and corpora.
type scoring struct {
	scorers map[scorerKey]*fulltext.Scorer
	corpora map[corpusKey]fulltext.Corpus
}

// scoredIndex returns the full-text index score() uses for a field of a
// kind: the first that covers it.
func scoredIndex(tx *engine.Tx, k *model.Kind, field string) (*model.Index, error) {
	if k == nil {
		return nil, pastErr(engine.CodeUnsupported, "score needs an entity with a kind, whose field has a full-text index")
	}
	for _, ix := range tx.Catalog().IndexesOn(k.ID) {
		if !ix.Text {
			continue
		}
		for _, key := range ix.Keys {
			if key.Field == field {
				return ix, nil
			}
		}
	}
	return nil, pastErr(engine.CodeUnsupported, "score needs a full-text index on %s.%s: define text index … on %s(%s)", k.Name, field, k.Name, field)
}

// corpus returns the statement's corpus figures for an index's field.
func (g *graph) corpus(ix *model.Index, field string) (fulltext.Corpus, error) {
	key := corpusKey{ix.ID, field}
	if c, ok := g.scoring.corpora[key]; ok {
		return c, nil
	}
	c, err := g.tx.TextCorpus(ix, field)
	if err != nil {
		return c, err
	}
	if g.scoring.corpora == nil {
		g.scoring.corpora = map[corpusKey]fulltext.Corpus{}
	}
	g.scoring.corpora[key] = c
	return c, nil
}

// keepScorer records a scorer for the rest of the statement.
func (g *graph) keepScorer(ix *model.Index, field, query string, sc *fulltext.Scorer) {
	if g.scoring.scorers == nil {
		g.scoring.scorers = map[scorerKey]*fulltext.Scorer{}
	}
	g.scoring.scorers[scorerKey{ix.ID, field, query}] = sc
}

// scorerFor returns the statement's scorer for a query on an index's
// field, building it the first time.
func (g *graph) scorerFor(ix *model.Index, field, query string, q *fulltext.Query) (*fulltext.Scorer, error) {
	if sc, ok := g.scoring.scorers[scorerKey{ix.ID, field, query}]; ok {
		return sc, nil
	}
	c, err := g.corpus(ix, field)
	if err != nil {
		return nil, err
	}
	df, err := g.tx.TextDocFreqs(ix, field, q)
	if err != nil {
		return nil, err
	}
	sc := fulltext.NewScorer(q, c, df)
	g.keepScorer(ix, field, query, sc)
	return sc, nil
}

func (g *graph) TextScorer(id value.ID, field, query string, q *fulltext.Query) (*fulltext.Scorer, error) {
	k, ok, err := g.kindOf(id)
	if err != nil || !ok {
		return nil, err
	}
	ix, err := scoredIndex(g.tx, k, field)
	if err != nil {
		return nil, err
	}
	return g.scorerFor(ix, field, query, q)
}

// TextScorer, as of a past time, scores the text then with the index's
// figures now: indexes have no history.
func (p *pastGraph) TextScorer(id value.ID, field, query string, q *fulltext.Query) (*fulltext.Scorer, error) {
	k, ok, err := p.entity(id)
	if err != nil || !ok {
		return nil, err
	}
	ix, err := scoredIndex(p.g.tx, k, field)
	if err != nil {
		return nil, err
	}
	return p.g.scorerFor(ix, field, query, q)
}
