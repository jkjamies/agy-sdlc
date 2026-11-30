package orchestrator

import (
	"errors"
	"fmt"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

// pruneEvery is how often the passes prune.
const pruneEvery = 24 * time.Hour

// prune clears the files of records that finished, merged, closed or
// declined, more than PruneAfter ago, at most once every pruneEvery, and
// marks each so. The records stay, so a finished ticket never starts again.
// A record with a message still to send isn't idle, so it waits, since
// sending it may need what pruning clears.
func (o *Orchestrator) prune(recs []store.Record) error {
	if o.Prune == nil || o.PruneAfter <= 0 {
		return nil
	}
	now := o.Now()
	if !o.pruned.IsZero() && now.Sub(o.pruned) < pruneEvery {
		return nil
	}
	o.pruned = now
	var errs []error
	for _, r := range recs {
		if r.Pruned || !idle(r) || now.Sub(r.Updated) < o.PruneAfter {
			continue
		}
		// As the table holds it: the pass's copy is ahead of it where a
		// step failed after changing it.
		rec, ok, err := o.Table.Get(r.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok || rec.Pruned || !idle(rec) || now.Sub(rec.Updated) < o.PruneAfter {
			continue
		}
		if err := o.Prune(rec); err != nil {
			errs = append(errs, fmt.Errorf("prune %s: %w", rec.ID, err))
			continue
		}
		// Marked without a move, so its state and reason say how it ended.
		rec.Pruned = true
		if err := o.Table.Put(rec); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
