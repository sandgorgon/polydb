package engine

import (
	"strings"
	"testing"

	"github.com/sandgorgon/polydb/internal/fulltext"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
	"github.com/sandgorgon/polydb/value"
)

// Ranking reads text lengths that only indexes defined or rebuilt by 1.1
// store. One from 1.0 keeps answering search() and asks to be rebuilt
// for score(); rebuilding stores the lengths, and the catalog keeps the
// mark across a restart.
func TestTextRankLengths(t *testing.T) {
	fs := vfs.NewMem()
	eng := openDisk(t, fs, "data")
	db := must(eng.CreateDatabase("test"))
	update(t, db, func(tx *Tx) error {
		_, err := tx.DefineKind(model.Kind{Name: "Doc", Fields: []model.FieldDef{fd("body", "text?")}})
		return err
	})
	bodies := []string{"apple apple banana", "apple cherry", "banana banana banana cherry date", "date"}
	var ids []value.ID
	for _, b := range bodies {
		ids = append(ids, create(t, db, "Doc", Fields{"body": value.MustText(b)}))
	}
	create(t, db, "Doc", Fields{}) // no text
	// An index as 1.0 defined it: no lengths.
	update(t, db, func(tx *Tx) error {
		e, err := tx.editing()
		if err != nil {
			return err
		}
		k, _ := tx.Catalog().Kind("Doc")
		if _, err := e.DefineIndex(model.Index{Name: "doc_body", Kind: k.ID, Text: true, Keys: []model.IndexKey{{Field: "body"}}}); err != nil {
			return err
		}
		ix, _ := tx.Catalog().Index("doc_body")
		return tx.buildIndex(ix)
	})
	q, _ := fulltext.Parse("apple OR cherry")
	db.View(func(tx *Tx) error {
		ix, _ := tx.Catalog().Index("doc_body")
		if got, err := tx.TextSearch(ix, "body", q); err != nil || len(got) != 3 {
			t.Errorf("search on a 1.0 index: %v, %v", got, err)
		}
		if _, err := tx.TextCorpus(ix, "body"); err == nil || !strings.Contains(err.Error(), "rebuild index doc_body") {
			t.Errorf("score on a 1.0 index: %v", err)
		}
		return nil
	})
	if err := db.VerifyIndexes(); err != nil {
		t.Fatalf("1.0 index: %v", err)
	}
	update(t, db, func(tx *Tx) error { return tx.RebuildIndex("doc_body") })

	check := func(db *DB) {
		t.Helper()
		db.View(func(tx *Tx) error {
			ix, _ := tx.Catalog().Index("doc_body")
			if !ix.Scored {
				t.Fatal("rebuilt index isn't scored")
			}
			c, err := tx.TextCorpus(ix, "body")
			if err != nil || c.Docs != 4 || c.AvgLen != 11.0/4 {
				t.Fatalf("corpus %+v, %v; want 4 texts of 2.75 words", c, err)
			}
			ranked, sc, err := tx.TextRank(ix, "body", q, c, nil)
			if err != nil || len(ranked) != 3 {
				t.Fatalf("rank: %v, %v", ranked, err)
			}
			for _, r := range ranked {
				i := 0
				for ids[i] != r.ID {
					i++
				}
				if want := sc.Score(fulltext.NewDoc(bodies[i])); r.Score != want {
					t.Errorf("%q: index gives %v, the text %v", bodies[i], r.Score, want)
				}
			}
			return nil
		})
	}
	check(db)
	if err := db.VerifyIndexes(); err != nil {
		t.Fatalf("after rebuild: %v", err)
	}
	eng.Close()
	eng = openDisk(t, fs, "data")
	defer eng.Close()
	db = must(eng.Database("test"))
	check(db)

	// Lengths follow updates and deletes.
	update(t, db, func(tx *Tx) error {
		if err := tx.Set(ids[3], Fields{"body": value.MustText("date date elderberry fig")}); err != nil {
			return err
		}
		return tx.Delete(ids[1])
	})
	if err := db.VerifyIndexes(); err != nil {
		t.Fatalf("after changes: %v", err)
	}
	db.View(func(tx *Tx) error {
		ix, _ := tx.Catalog().Index("doc_body")
		c, err := tx.TextCorpus(ix, "body")
		if err != nil || c.Docs != 3 || c.AvgLen != 12.0/3 {
			t.Errorf("corpus after changes %+v, %v; want 3 texts of 4 words", c, err)
		}
		return nil
	})

	// Statistics carry the word totals, and the corpus reads them: a
	// kind this small is sampled whole, so they agree with the count.
	s, err := db.Analyze("Doc")
	if err != nil {
		t.Fatal(err)
	}
	if c := s.Column(model.IndexKey{Field: "body"}); c == nil || !c.HasWords || c.Words != 12 || c.Present != 3 {
		t.Fatalf("stats %+v", c)
	}
	db.View(func(tx *Tx) error {
		ix, _ := tx.Catalog().Index("doc_body")
		c, err := tx.TextCorpus(ix, "body")
		if err != nil || c.Docs != 3 || c.AvgLen != 4 {
			t.Errorf("corpus from stats %+v, %v", c, err)
		}
		return nil
	})
}
