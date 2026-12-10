package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nikolalohinski/free-go/types"
)

// Mock WebSocket event delivery contract:
//
//   - Per-subscriber delivery goroutine (non-blocking mutations): ListenEvents
//     spawns one dedicated goroutine (runSubscriber) per active subscriber,
//     backed by a per-subscriber FIFO queue. API mutations (CreateVirtualDisk,
//     ResizeVirtualDisk, VM power transitions, EmitEvent/EmitRawEvent) commit
//     state under c.mu, enqueue a per-subscriber deep copy (cloneEvent) into
//     each matching subscriber's FIFO queue, release c.mu, and return
//     immediately without ever waiting for consumers to drain.
//   - Per-subscriber FIFO ordering: Enqueuing executes under c.mu immediately
//     after the state mutation is committed, preserving exact commit order per
//     subscriber and ensuring any state read triggered by an event (which
//     acquires c.mu.RLock) observes already-committed state.
//   - 10-slot channel with blocking send: Each subscriber receives a channel of
//     capacity 10 (eventChannelBufferSize, matching free-go/client/events.go),
//     and runSubscriber performs a blocking send into that channel so
//     backpressure remains visible to slow consumers.
//   - Single deliberate deviation from real free-go (client/events.go):
//     runSubscriber aborts a blocked send when the subscriber's context is
//     canceled (select { case sub.ch <- ev: case <-sub.ctx.Done(): return }),
//     whereas free-go's listener goroutine sends unconditionally and can block
//     forever on a stalled consumer. A fake that hangs the test suite forever
//     is worse than dropping undelivered events during teardown, and the
//     provider's waiter always drains its channel, making this deviation
//     unobservable in real use.
//   - Teardown safety: runSubscriber is the sole goroutine that ever sends on
//     or closes sub.ch. On context cancellation it unregisters under c.mu
//     (never nesting c.mu inside sub.mu), marks sub.closed = true and drops
//     remaining queued items under sub.mu, and then closes sub.ch, making
//     send-on-closed-channel panics and teardown data races impossible by
//     construction.
//   - Non-draining FIFO visibility (hard cap): Each subscriber's internal FIFO
//     queue is capped at MaxSubscriberQueueSize pending events rather than
//     growing silently or reintroducing caller-side blocking. Exceeding the cap
//     panics immediately with an actionable message naming the subscriber ID,
//     cap, and channel buffer size; deferred unlocks keep both sub.mu and c.mu
//     clean if a test recovers the panic.
const (
	// eventChannelBufferSize matches free-go/client/events.go: make(chan types.Event, 10).
	eventChannelBufferSize = 10

	// MaxSubscriberQueueSize bounds per-subscriber pending FIFO growth so a
	// never-draining subscriber fails loudly instead of growing memory silently.
	MaxSubscriberQueueSize = 1024
)

type eventSubscriber struct {
	id     int64
	ch     chan types.Event
	ctx    context.Context
	filter map[string]struct{}

	mu     sync.Mutex
	queue  []types.Event
	notify chan struct{}
	closed bool
}

func (s *eventSubscriber) enqueue(ev types.Event) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.queue) >= MaxSubscriberQueueSize {
		id := s.id
		s.mu.Unlock()
		panic(fmt.Sprintf(
			"mock.Client: event subscriber %d pending FIFO queue exceeded cap of %d events (channel buffer=%d); drain the ListenEvents channel or cancel its context",
			id, MaxSubscriberQueueSize, eventChannelBufferSize,
		))
	}
	s.queue = append(s.queue, ev)
	s.mu.Unlock()

	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *eventSubscriber) dequeue() (types.Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.queue) == 0 {
		return types.Event{}, false
	}
	ev := s.queue[0]
	s.queue[0] = types.Event{}
	s.queue = s.queue[1:]
	if len(s.queue) == 0 {
		s.queue = nil
	}
	return ev, true
}

// ListenEvents subscribes to mock WebSocket events matching any of the
// requested EventDescription filters. See the package delivery contract above
// for buffer size, ordering, cancellation, teardown, and FIFO cap semantics.
func (c *Client) ListenEvents(ctx context.Context, events []types.EventDescription) (chan types.Event, error) {
	if err := c.checkError(ctx, "ListenEvents"); err != nil {
		return nil, err
	}

	filter := make(map[string]struct{}, len(events))
	for _, ev := range events {
		desc := ev
		filter[desc.String()] = struct{}{}
	}

	c.mu.Lock()
	c.nextSubID++
	subID := c.nextSubID
	sub := &eventSubscriber{
		id:     subID,
		ch:     make(chan types.Event, eventChannelBufferSize),
		ctx:    ctx,
		filter: filter,
		notify: make(chan struct{}, 1),
	}
	c.subscribers[subID] = sub
	c.mu.Unlock()

	go c.runSubscriber(subID, sub)

	return sub.ch, nil
}

func (c *Client) runSubscriber(subID int64, sub *eventSubscriber) {
	defer func() {
		// Unregister under c.mu first (lock order never nests c.mu inside sub.mu),
		// then mark closed under sub.mu, then close sub.ch. Because runSubscriber
		// is the sole goroutine that ever sends on or closes sub.ch, closing here
		// cannot panic or race with any send.
		c.mu.Lock()
		delete(c.subscribers, subID)
		c.mu.Unlock()

		sub.mu.Lock()
		sub.closed = true
		sub.queue = nil
		sub.mu.Unlock()

		close(sub.ch)
	}()

	for {
		if sub.ctx.Err() != nil {
			return
		}

		ev, ok := sub.dequeue()
		if !ok {
			select {
			case <-sub.ctx.Done():
				return
			case <-sub.notify:
				continue
			}
		}

		// Single deliberate deviation from free-go/client/events.go: abort
		// blocked delivery when sub.ctx is canceled (see contract comment above).
		select {
		case sub.ch <- ev:
		case <-sub.ctx.Done():
			return
		}
	}
}

// EmitEvent marshals result into a successful WebSocketNotification matching
// desc and enqueues it for delivery to all matching active subscribers.
func (c *Client) EmitEvent(desc types.EventDescription, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("marshal event payload: %w", err)
	}

	ev := types.Event{
		Notification: types.WebSocketNotification{
			Action:  types.WebSocketAction(desc.String()),
			Success: true,
			Source:  desc.Source,
			Event:   desc.Name,
			Result:  raw,
		},
	}

	c.EmitRawEvent(desc, ev)
	return nil
}

// EmitRawEvent enqueues a pre-constructed Event to all active subscribers whose
// filter matches desc. Enqueuing is strictly non-blocking so a stalled consumer
// never delays the caller or other subscribers.
func (c *Client) EmitRawEvent(desc types.EventDescription, event types.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.enqueueEventLocked(desc, event)
}

// emitEventLocked marshals result and enqueues a per-subscriber deep copy for
// every matching active subscriber while c.mu is held (after state mutation has
// been committed).
func (c *Client) emitEventLocked(desc types.EventDescription, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		return
	}

	c.enqueueEventLocked(desc, types.Event{
		Notification: types.WebSocketNotification{
			Action:  types.WebSocketAction(desc.String()),
			Success: true,
			Source:  desc.Source,
			Event:   desc.Name,
			Result:  raw,
		},
	})
}

func cloneEvent(event types.Event) types.Event {
	out := event
	if event.Notification.Result != nil {
		raw := make(json.RawMessage, len(event.Notification.Result))
		copy(raw, event.Notification.Result)
		out.Notification.Result = raw
	}
	return out
}

func (c *Client) enqueueEventLocked(desc types.EventDescription, event types.Event) {
	key := desc.String()
	for _, sub := range c.subscribers {
		if len(sub.filter) > 0 {
			if _, ok := sub.filter[key]; !ok {
				continue
			}
		}
		sub.enqueue(cloneEvent(event))
	}
}
