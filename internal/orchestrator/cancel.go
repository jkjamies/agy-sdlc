package orchestrator

import (
	"fmt"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
)

// Cancel cancels the task a record has queued or running, at the owner's
// word, on the page or at the command line. One still waiting leaves the
// queue; one a worker runs stops, its agent and checks with it. Either way
// the queue reports it cancelled, and the record then waits for the owner,
// not counted as a failure. It says which.
func (o *Orchestrator) Cancel(id string) (string, error) {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no record %s", id)
	}
	if waiting([]store.Record{rec}, rec.Task.ID) == nil {
		return "", fmt.Errorf("%s has no task queued or running: it is %s", id, rec.State)
	}
	c, err := o.Queue.Cancel(rec.Task.ID)
	if err != nil {
		return "", err
	}
	switch c {
	case queue.Dropped:
		rec.Remark("the owner cancelled its task before it ran", o.Now())
		return id + "'s task won't run; it waits for you from the next pass.", o.Table.Put(rec)
	case queue.Stopping:
		rec.Remark("the owner cancelled its run, which stops within seconds", o.Now())
		return id + "'s run is stopping; it waits for you once it has.", o.Table.Put(rec)
	}
	return "", fmt.Errorf("%s's task is neither queued nor running: its result is in, for the next pass", id)
}
