package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nikolalohinski/free-go/types"
)

// eventChannelBufferSize matches free-go/client/events.go: make(chan types.Event, 10).
const eventChannelBufferSize = 10

type eventSubscriber struct {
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
// requested EventDescription filters. The returned channel uses buffer size 10
// matching free-go/client/events.go. Each subscriber runs its own delivery
// goroutine backed by a per-subscriber FIFO queue so API mutations enqueue and
// return immediately (mirroring real Freebox HTTP calls, which never block on
// WebSocket consumers) while the subscriber's goroutine performs blocking
// delivery into the 10-slot channel and is the sole closer of that channel on
// context cancellation.
func (c *Client) ListenEvents(ctx context.Context, events []types.EventDescription) (chan types.Event, error) {
	if err := c.checkError(ctx, "ListenEvents"); err != nil {
		return nil, err
	}

	filter := make(map[string]struct{}, len(events))
	for _, ev := range events {
		desc := ev
		filter[desc.String()] = struct{}{}
	}

	sub := &eventSubscriber{
		ch:     make(chan types.Event, eventChannelBufferSize),
		ctx:    ctx,
		filter: filter,
		notify: make(chan struct{}, 1),
	}

	c.mu.Lock()
	c.nextSubID++
	subID := c.nextSubID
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

		// Single deliberate deviation from the real free-go client (client/events.go):
		// free-go's listener goroutine sends unconditionally on its 10-slot channel
		// and can block forever on a stalled consumer, whereas the mock aborts
		// delivery when that subscription's context is canceled. A fake that hangs
		// the test suite forever is worse than one that drops a delivery during
		// teardown, and the provider's waiter always drains its channel, so this
		// deviation is unobservable in real use.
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
	c.enqueueEventLocked(desc, event)
	c.mu.Unlock()
}

// emitEventLocked marshals result and enqueues a per-subscriber deep copy for
// every matching active subscriber while c.mu is held (after state mutation has
// been committed). Callers return immediately after releasing c.mu; each
// subscriber's own goroutine performs the blocking send into its 10-slot
// channel, preserving per-subscriber commit ordering without blocking mutations.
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
