package fulltext

import (
	"math"
	"strings"
)

// Ranking (spec/rhizome.md §8.7): score() rates how well a text matches a
// query with BM25. Each item of the query's clauses that aren't
// exclusions (a word, a prefix or a phrase) adds
//
//	idf × tf × (k1 + 1) / (tf + k1 × (1 − b + b × len / avglen))
//
// where tf is how often the item occurs in the text, len the text's
// length in words, avglen the average length of the field's texts, and
// idf = ln(1 + (N − df + 0.5) / (df + 0.5)) for N texts of which df
// contain the item. Exclusions add nothing; a text containing none of
// the items scores 0.
//
// The same Scorer gives the score both from a text (Score) and from the
// counts a full-text index holds (ScoreCounts), with the same arithmetic
// in the same order, so the two agree exactly.

// BM25 parameters: the usual defaults.
const (
	K1 = 1.2
	B  = 0.75
)

// Corpus is what a score needs to know about all of a field's texts.
type Corpus struct {
	Docs   float64 // texts: entities with a value in the field
	AvgLen float64 // their average length in words
}

// Positive returns the items whose occurrences add to a score: those of
// the clauses that aren't exclusions, in order.
func (q *Query) Positive() []Item {
	var out []Item
	for _, c := range q.Clauses {
		if !c.Not {
			out = append(out, c.Any...)
		}
	}
	return out
}

// Scorer scores texts for one query and one field.
type Scorer struct {
	Items []Item
	idf   []float64
	avg   float64
}

// NewScorer returns a scorer for q's positive items, where df[i] is the
// number of texts containing Items[i].
func NewScorer(q *Query, c Corpus, df []int) *Scorer {
	s := &Scorer{Items: q.Positive(), avg: c.AvgLen}
	s.idf = make([]float64, len(s.Items))
	for i := range s.Items {
		n, d := c.Docs, 0.0
		if i < len(df) {
			d = float64(df[i])
		}
		n = math.Max(n, d) // statistics are sampled: never fewer texts than hold a word
		s.idf[i] = math.Log(1 + (n-d+0.5)/(d+0.5))
	}
	return s
}

// ScoreCounts scores a text from tf[i], how often Items[i] occurs in it,
// and its length in words.
func (s *Scorer) ScoreCounts(tf []int, length int) float64 {
	norm := K1
	if s.avg > 0 {
		norm = K1 * (1 - B + B*float64(length)/s.avg)
	}
	sum := 0.0
	for i, n := range tf {
		if n == 0 {
			continue
		}
		f := float64(n)
		sum += s.idf[i] * f * (K1 + 1) / (f + norm)
	}
	return sum
}

// Score scores a prepared text.
func (s *Scorer) Score(d Doc) float64 {
	tf := make([]int, len(s.Items))
	for i, it := range s.Items {
		tf[i] = it.Count(d)
	}
	return s.ScoreCounts(tf, Length(d))
}

// Length returns a prepared text's length in words.
func Length(d Doc) int {
	n := 0
	for _, ps := range d {
		n += len(ps)
	}
	return n
}

// Count returns how often an item occurs in a prepared text: a word or a
// prefix once per matching word, a phrase once per place it starts.
func (it Item) Count(d Doc) int {
	if it.Prefix {
		n := 0
		for w, ps := range d {
			if strings.HasPrefix(w, it.Words[0]) {
				n += len(ps)
			}
		}
		return n
	}
	return PhraseCount(d[it.Words[0]], func(i, p int) bool { return hasPos(d[it.Words[i]], p) }, len(it.Words))
}

// PhraseCount counts the starts in first (positions of a phrase's first
// word) where each later word i (1 ≤ i < words) is at start+i, as has
// reports.
func PhraseCount(first []int, has func(i, p int) bool, words int) int {
	n := 0
	for _, p := range first {
		ok := true
		for i := 1; i < words; i++ {
			if !has(i, p+i) {
				ok = false
				break
			}
		}
		if ok {
			n++
		}
	}
	return n
}
