package page

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

const (
	maxSSESubscribers      = 32
	sseSubBufferSize       = 16
	defaultSSELiveInterval = 1500 * time.Millisecond
	defaultSSEIdleInterval = 10 * time.Second
	sseWriteTimeout        = 10 * time.Second
)

type sseEvent struct {
	Kind     string
	RecordID string
	Rev      uint64
}

type ssePayload struct {
	Rev      uint64    `json:"rev"`
	Live     bool      `json:"live"`
	RecordID string    `json:"recordId,omitempty"`
	Now      time.Time `json:"now"`
}

type sseSub struct {
	ch       chan sseEvent
	recordID string
}

type sseBroker struct {
	mu           sync.Mutex
	subs         map[uint64]*sseSub
	nextID       uint64
	rev          uint64
	closed       chan struct{}
	isClosed     bool
	liveSampleMu sync.Mutex
	liveValid    bool
	liveVal      bool
	liveRev      uint64
	liveAt       time.Time
}

func newSSEBroker() *sseBroker {
	return &sseBroker{
		subs:   make(map[uint64]*sseSub),
		closed: make(chan struct{}),
	}
}

func (p *Page) broker() *sseBroker {
	p.eventsOnce.Do(func() {
		p.events = newSSEBroker()
	})
	return p.events
}

// Close shuts down any active SSE subscribers attached to p.
func (p *Page) Close() {
	b := p.broker()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isClosed {
		b.isClosed = true
		close(b.closed)
	}
}

func (b *sseBroker) subscribe(recordID string) (uint64, *sseSub, uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isClosed || len(b.subs) >= maxSSESubscribers {
		return 0, nil, b.rev, false
	}
	b.nextID++
	id := b.nextID
	sub := &sseSub{ch: make(chan sseEvent, sseSubBufferSize), recordID: strings.ToLower(recordID)}
	b.subs[id] = sub
	return id, sub, b.rev, true
}

func (b *sseBroker) unsubscribe(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.subs, id)
}

func (b *sseBroker) currentRev() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rev
}

func (b *sseBroker) notify(kind, recordID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isClosed {
		return
	}
	b.rev++
	ev := sseEvent{Kind: kind, RecordID: recordID, Rev: b.rev}
	lowID := strings.ToLower(recordID)
	for _, sub := range b.subs {
		// Deliver board/setup events to all subscribers, and record-scoped
		// events to subscribers watching that record or watching all events.
		if sub.recordID != "" && lowID != "" && sub.recordID != lowID && kind != "board" && kind != "setup" {
			continue
		}
		enqueueCoalesced(sub.ch, ev)
	}
}

func enqueueCoalesced(ch chan sseEvent, ev sseEvent) {
	select {
	case ch <- ev:
		return
	default:
	}
	// Drop one stale pending event so slow subscribers never stall mutations.
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- ev:
	default:
	}
}

// NotifyBoard wakes active SSE subscribers watching the board (and recordID,
// when valid) after an asynchronous or deferred board mutation completes.
func (p *Page) NotifyBoard(recordID string) {
	p.notifyMutation("board", recordID)
}

// NotifySetup wakes active SSE subscribers watching Setup after an
// asynchronous setup change (such as post-login repository sync) completes.
func (p *Page) NotifySetup() {
	p.notifyMutation("setup", "")
}

func (p *Page) notifyMutation(kind, recordID string) {
	b := p.broker()
	b.notify(kind, recordID)
	if recordID != "" && store.ValidID(recordID) {
		b.notify("record:"+recordID, recordID)
	}
}

func (p *Page) sseIntervals() (live, idle time.Duration) {
	live = p.SSELiveInterval
	if live <= 0 {
		live = defaultSSELiveInterval
	}
	idle = p.SSEIdleInterval
	if idle <= 0 {
		idle = defaultSSEIdleInterval
	}
	return live, idle
}

func (p *Page) isLiveActivity(recordID string) bool {
	if recordID != "" {
		row, code, _ := p.lookupRow(recordID)
		return code == http.StatusOK && row.live()
	}
	return p.boardLiveActivity()
}

// boardLiveActivity shares one board liveness evaluation across concurrent SSE
// subscribers within a short window (invalidated immediately on any broker
// mutation) so N subscribers do not rebuild and sort the board N times per tick.
func (p *Page) boardLiveActivity() bool {
	b := p.broker()
	liveInt, _ := p.sseIntervals()
	ttl := min(liveInt/2, time.Second)
	now := p.now()

	b.mu.Lock()
	if b.liveValid && b.liveRev == b.rev && now.Sub(b.liveAt) < ttl {
		val := b.liveVal
		b.mu.Unlock()
		return val
	}
	b.mu.Unlock()

	b.liveSampleMu.Lock()
	defer b.liveSampleMu.Unlock()

	now = p.now()
	b.mu.Lock()
	if b.liveValid && b.liveRev == b.rev && now.Sub(b.liveAt) < ttl {
		val := b.liveVal
		b.mu.Unlock()
		return val
	}
	rev := b.rev
	b.mu.Unlock()

	val := p.collectBoard().LiveRefresh
	b.mu.Lock()
	if b.rev == rev {
		b.liveValid = true
		b.liveVal = val
		b.liveRev = rev
		b.liveAt = p.now()
	}
	b.mu.Unlock()
	return val
}

func (p *Page) apiEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeAPIMethodNotAllowed(w, "GET, HEAD")
		return
	}
	recordID := strings.TrimSpace(r.URL.Query().Get("record"))
	if recordID != "" && !store.ValidID(recordID) {
		writeAPIError(w, http.StatusBadRequest, "no such record")
		return
	}
	b := p.broker()
	subID, sub, rev, ok := b.subscribe(recordID)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "too many event subscribers")
		return
	}
	defer b.unsubscribe(subID)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}

	live := p.isLiveActivity(recordID)
	if !writeSSEFrame(w, rc, "heartbeat", ssePayload{Rev: rev, Live: live, RecordID: recordID, Now: p.now()}) {
		return
	}

	liveInt, idleInt := p.sseIntervals()
	nextInterval := func(active bool) time.Duration {
		if active {
			return liveInt
		}
		return idleInt
	}
	timer := time.NewTimer(nextInterval(live))
	defer timer.Stop()

	ctxDone := r.Context().Done()
	for {
		select {
		case <-ctxDone:
			return
		case <-b.closed:
			return
		case ev := <-sub.ch:
			live = p.isLiveActivity(recordID)
			payload := ssePayload{Rev: ev.Rev, Live: live, RecordID: plain(ev.RecordID), Now: p.now()}
			if !writeSSEFrame(w, rc, ev.Kind, payload) {
				return
			}
			resetTimer(timer, nextInterval(live))
		case <-timer.C:
			live = p.isLiveActivity(recordID)
			eventName := "heartbeat"
			if live {
				eventName = "board"
				if recordID != "" {
					eventName = "record:" + recordID
				}
			}
			payload := ssePayload{Rev: b.currentRev(), Live: live, RecordID: recordID, Now: p.now()}
			if !writeSSEFrame(w, rc, eventName, payload) {
				return
			}
			timer.Reset(nextInterval(live))
		}
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

func writeSSEFrame(w http.ResponseWriter, rc *http.ResponseController, eventName string, payload ssePayload) bool {
	safeEvent := strings.ReplaceAll(strings.ReplaceAll(plain(eventName), "\n", ""), "\r", "")
	if safeEvent == "" {
		safeEvent = "heartbeat"
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	// Bound each write + flush so a stalled reader cannot pin a subscriber slot,
	// then clear the deadline while waiting for the next tick.
	_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", safeEvent, data); err != nil {
		return false
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	_ = rc.SetWriteDeadline(time.Time{})
	return true
}
