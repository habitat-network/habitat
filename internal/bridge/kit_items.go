package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"

	"gorm.io/gorm"
)

const (
	genOpenKey = kitStatePrefix + "gen/open"
	genLastKey = kitStatePrefix + "gen/last"
	// staleBatch is how many stale items Stale reads at a time.
	staleBatch = 500
)

// ErrNoOpenGeneration is returned by [KitItems.TouchScope] when no
// generation is open.
var ErrNoOpenGeneration = errors.New("no item generation is open")

// KitItems is the map from the source's objects to the records written for
// them.
type KitItems struct{ k *Kit }

// Items returns the kit's item map.
func (k *Kit) Items() *KitItems { return &KitItems{k: k} }

// Get returns the records written for externalID, one per collection. It is
// empty for an item never written.
func (i *KitItems) Get(ctx context.Context, externalID string) ([]Item, error) {
	var rows []Item
	err := i.k.deps.DB.WithContext(ctx).
		Where("connection = ? AND external_id = ?", i.k.conn.ID, externalID).
		Order("collection").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("get items: %w", err)
	}
	return rows, nil
}

// BeginGeneration opens a generation of the item map for a full crawl, which
// [KitItems.Touch] marks items with and [KitItems.Stale] reads back. A crawl
// that runs in slices over several jobs calls it at the start of each: while a
// generation is open it returns that one, with resumed true, until
// [KitItems.EndGeneration] closes it.
func (i *KitItems) BeginGeneration(ctx context.Context) (gen int64, resumed bool, err error) {
	k := i.k
	err = k.write(ctx, func(tx *gorm.DB) error {
		open, found, err := readGeneration(ctx, tx, k.conn.ID, genOpenKey)
		if err != nil {
			return err
		}
		if found {
			gen, resumed = open, true
			return nil
		}
		last, _, err := readGeneration(ctx, tx, k.conn.ID, genLastKey)
		if err != nil {
			return err
		}
		gen, resumed = last+1, false
		raw, err := json.Marshal(gen)
		if err != nil {
			return err
		}
		if err := putState(tx, k.conn.ID, genLastKey, raw); err != nil {
			return err
		}
		return putState(tx, k.conn.ID, genOpenKey, raw)
	})
	if err != nil {
		return 0, false, fmt.Errorf("begin generation: %w", err)
	}
	return gen, resumed, nil
}

// Generation returns the open generation, with open true, or else the last
// generation begun (0 if none ever was), with open false. It writes nothing,
// and is not fenced.
func (i *KitItems) Generation(ctx context.Context) (gen int64, open bool, err error) {
	k := i.k
	gen, open, err = readGeneration(ctx, k.deps.DB, k.conn.ID, genOpenKey)
	if err != nil || open {
		return gen, open, err
	}
	gen, _, err = readGeneration(ctx, k.deps.DB, k.conn.ID, genLastKey)
	return gen, false, err
}

// EndGeneration closes the open generation, if any: the crawl finished, so
// the next one starts a new generation.
func (i *KitItems) EndGeneration(ctx context.Context) error {
	k := i.k
	return k.write(ctx, func(tx *gorm.DB) error {
		return tx.Where("connection = ? AND key = ?", k.conn.ID, genOpenKey).
			Delete(&State{}).Error
	})
}

func readGeneration(
	ctx context.Context, db *gorm.DB, conn ConnectionID, key string,
) (int64, bool, error) {
	var row State
	err := db.WithContext(ctx).Where("connection = ? AND key = ?", conn, key).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read generation: %w", err)
	}
	var gen int64
	if err := json.Unmarshal(row.Value, &gen); err != nil {
		return 0, false, fmt.Errorf("decode generation: %w", err)
	}
	return gen, true, nil
}

// Touch marks every record of externalID as seen in generation. It counts
// toward [Kit.Partial]'s failure fraction.
func (i *KitItems) Touch(ctx context.Context, externalID string, generation int64) error {
	k := i.k
	k.run.mu.Lock()
	k.run.touches++
	k.run.mu.Unlock()
	return k.write(ctx, func(tx *gorm.DB) error {
		return tx.Model(&Item{}).
			Where("connection = ? AND external_id = ?", k.conn.ID, externalID).
			Update("generation", generation).Error
	})
}

// TouchScope marks every record of every item in the space of spaceKey as
// seen in the open generation, in one statement however many there are: a
// scope that cannot be read this crawl keeps what it has. A key with no
// space touches nothing. With no generation open it returns
// [ErrNoOpenGeneration]. Unlike [KitItems.Touch] it does not count toward
// [Kit.Partial]'s failure fraction: the items were kept, not read.
func (i *KitItems) TouchScope(ctx context.Context, spaceKey string) error {
	k := i.k
	return k.write(ctx, func(tx *gorm.DB) error {
		gen, open, err := readGeneration(ctx, tx, k.conn.ID, genOpenKey)
		if err != nil {
			return err
		}
		if !open {
			return ErrNoOpenGeneration
		}
		space := tx.Model(&Space{}).Select("space").
			Where("connection = ? AND key = ?", k.conn.ID, spaceKey)
		return tx.Model(&Item{}).
			Where("connection = ? AND space IN (?)", k.conn.ID, space).
			Update("generation", gen).Error
	})
}

// Stale yields the item rows not seen in generation, in order of external id.
// It reads in batches, so the caller may delete what it yields while ranging.
// An item with records in several collections yields one row for each.
func (i *KitItems) Stale(ctx context.Context, generation int64) iter.Seq2[Item, error] {
	return func(yield func(Item, error) bool) {
		var afterID, afterCollection string
		for {
			var rows []Item
			err := i.k.deps.DB.WithContext(ctx).
				Where("connection = ? AND generation <> ?", i.k.conn.ID, generation).
				Where("external_id > ? OR (external_id = ? AND collection > ?)",
					afterID, afterID, afterCollection).
				Order("external_id, collection").Limit(staleBatch).Find(&rows).Error
			if err != nil {
				yield(Item{}, fmt.Errorf("list stale items: %w", err))
				return
			}
			for _, row := range rows {
				if !yield(row, nil) {
					return
				}
			}
			if len(rows) < staleBatch {
				return
			}
			last := rows[len(rows)-1]
			afterID, afterCollection = last.ExternalID, string(last.Collection)
		}
	}
}
