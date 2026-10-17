package orchestrator

import (
	"errors"
	"fmt"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
)

// pruneEvery is how often the passes prune.
const pruneEvery = 24 * time.Hour

// prune clears the files of records that finished, merged, closed or
// declined, more than PruneAfter ago, at most once every pruneEvery, and
// marks each so. The records stay, so a finished ticket never starts again.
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
	for _, rec := range recs {
		finished := rec.State == store.Merged || rec.State == store.Closed || rec.State == store.Declined
		if rec.Pruned || !finished || now.Sub(rec.Updated) < o.PruneAfter {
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
