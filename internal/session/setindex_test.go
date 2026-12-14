package session

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sandgorgon/polydb/internal/engine"
	"github.com/sandgorgon/polydb/internal/storage/vfs"
)

// Indexes on sets and lists stay right through changes, deletes, type
// changes, background builds and backups, also for collections stored
// item by item.
func TestSetIndexLifecycle(t *testing.T) {
	fs := vfs.NewMem()
	eng, err := engine.Open(engine.Options{Dir: "/data", FS: fs, ItemThreshold: 3, HistorySweep: -1, StatsRefresh: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	mustExec(t, eng, "", `create database test`)
	mustExec(t, eng, "test", `define kind P { name: text, tags: set<text> default {}, nums: list<int> default [] }`)
	var b strings.Builder
	b.WriteString("begin;")
	for i := range 1500 {
		fmt.Fprintf(&b, `create P { name: "p%d", tags: {"t%d", "a", "b", "c", "d"}, nums: [%d, %d] };`, i, i%7, i%3, i%5)
	}
	mustExec(t, eng, "test", b.String()+"commit")
	mustExec(t, eng, "test", `define index by_tag on P(tags); define index by_num on P(nums)`)
	db, _ := eng.Database("test")
	waitReady(t, db)
	verify(t, eng, "built")
	if n := entries(t, eng, "by_tag"); n != 7500 {
		t.Errorf("by_tag has %d entries", n)
	}
	for _, step := range []string{
		`find P p | where "t3" in p.tags | update p set tags ++= {"x"}`,
		`find P p | where "t4" in p.tags | update p set tags --= {"a", "b", "t4"}`,
		`find P p | where "t5" in p.tags | update p set tags = {}`,
		`find P p | where "t6" in p.tags | delete p`,
		`find P p | where 4 in p.nums | update p set nums ++= [9], name = "n"`,
		`alter kind P add note: text?`,
		`drop index by_num; alter kind P alter nums : list<text>`,
		`define index by_num on P(nums)`,
		`analyze kind P`,
	} {
		mustExec(t, eng, "test", step)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := db.WaitAlters(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		waitReady(t, db)
		verify(t, eng, step)
	}
	if _, err := db.Backup(context.Background(), fs, "/backup"); err != nil {
		t.Fatal(err)
	}
	cp, info, err := eng.RestoreDatabase(context.Background(), "copy", fs, "/backup")
	if err != nil {
		t.Fatal(err)
	}
	if info.Format != 2 {
		t.Errorf("backup format %d", info.Format)
	}
	if err := cp.VerifyIndexes(); err != nil {
		t.Error(err)
	}
}

func waitReady(t *testing.T, db *engine.DB) {
	t.Helper()
	for range 1000 {
		ready := true
		err := db.View(func(tx *engine.Tx) error {
			for _, k := range tx.Catalog().Kinds() {
				for _, ix := range tx.Catalog().IndexesOn(k.ID) {
					st, err := tx.IndexState(ix)
					if err != nil {
						return err
					}
					ready = ready && st.Ready
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("indexes still building")
}
