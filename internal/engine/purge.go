package engine

import (
	"time"

	"github.com/sandgorgon/polydb/internal/keys"
	"github.com/sandgorgon/polydb/internal/model"
	"github.com/sandgorgon/polydb/internal/storage"
	"github.com/sandgorgon/polydb/value"
)

// Purging one entity's history (spec/rhizome.md §10): an erasure request
// needs a person gone now, not when retention ends. The engine removes
// the entity's stored versions and its life record at once; the
// collector frees large values they alone referenced. Each purge that
// commits is handed to Options.OnPurge, which the server writes to its
// log.

// Purge records one entity's history purge, for the log. It holds no
// values, only what identifies the purge.
type Purge struct {
	Time     time.Time // when it committed
	User     string
	Database string
	Entity   value.ID
	Versions int  // field versions removed
	Deleted  bool // the entity was deleted, now or before
}

// PurgeHistory removes what entity id's history holds: every stored
// version of its fields and its life record, so that no read as of any
// time finds it. id may be a deleted entity whose kind keeps history, or
// a current one; then its history starts again now, from its current
// values, and reads as of an earlier time don't find it. It reports
// whether there was anything to remove.
func (tx *Tx) PurgeHistory(id value.ID) (bool, error) {
	if err := tx.markBlobsDirty(id); err != nil {
		return false, err
	}
	versions := 0
	p := keys.HistoryEntity(id)
	if err := tx.scan(p, false, func(_, _ []byte) error {
		versions++
		return nil
	}); err != nil {
		return false, err
	}
	tx.t.DeleteRange(p, storage.PrefixEnd(p))
	life, err := tx.life(id)
	if err != nil {
		return false, err
	}
	if life != nil {
		tx.t.Delete(keys.Life(id))
		tx.t.Delete(keys.HistKind(life.Kind, id))
	}
	if versions == 0 && life == nil {
		return false, nil
	}

	n, live, err := tx.Exists(id)
	if err != nil {
		return false, err
	}
	live = live && n == model.NodeEntity
	if live {
		if err := tx.restartHistory(id); err != nil {
			return false, err
		}
	}
	tx.purged = append(tx.purged, Purge{User: tx.user, Database: tx.db.name, Entity: id, Versions: versions, Deleted: !live})
	return true, nil
}

// restartHistory starts a current entity's history again after a purge:
// its fields with history get their current value as a version now, and
// a life record created now says it didn't exist before, as far as reads
// of the past can tell.
func (tx *Tx) restartHistory(id value.ID) error {
	st, err := tx.loadForUpdate(id)
	if err != nil {
		return err
	}
	now := tx.timeNow()
	recorded := false
	for name, f := range st.fields {
		if !historyOf(st.kind, fieldDef(st.kind, f)).On {
			continue
		}
		b, ok, err := tx.get(keys.Field(id, name))
		if err != nil {
			return err
		}
		var v value.Value
		if ok {
			sf, err := keys.DecodeField(id, name, b, tx.Catalog())
			if err != nil {
				return wrap(CodeInternal, err)
			}
			// As stored: a large value stays a blob reference.
			if v, err = tx.whole(sf.Value); err != nil {
				return err
			}
		}
		tx.t.Set(keys.History(id, name, now), keys.EncodeVersion(v))
		recorded = true
	}
	tracked := st.kind != nil && st.kind.History.On
	if !recorded && !tracked {
		return nil
	}
	var kind value.ID
	if st.kind != nil {
		kind = st.kind.ID
	}
	if tracked {
		tx.t.Set(keys.HistKind(kind, id), nil)
	}
	tx.t.Set(keys.Life(id), keys.EncodeLife(keys.LifeRecord{Kind: kind, Created: now}))
	return nil
}

// notePurges hands the purges of a committed transaction to the log.
func (tx *Tx) notePurges() {
	if len(tx.purged) == 0 || tx.db.eng == nil || tx.db.eng.opts.OnPurge == nil {
		return
	}
	now := time.Now()
	for _, p := range tx.purged {
		p.Time = now
		tx.db.eng.opts.OnPurge(p)
	}
}
