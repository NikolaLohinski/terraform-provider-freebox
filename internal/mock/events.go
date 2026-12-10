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
	wg     sync.WaitGroup // counts in-flight deliveries executing outside c.mu
}

type eventDelivery struct {
	sub   *eventSubscriber
	event types.Event
}

// ListenEvents subscribes to mock WebSocket events matching any of the
// requested EventDescription filters. The returned channel uses buffer size 10
// matching free-go/client/events.go. When ctx is canceled, the subscriber is
// unregistered and the returned channel is closed only after all in-flight
// deliveries targeting it have exited, avoiding any send-on-closed-channel
// panic or data race.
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
	}

	c.mu.Lock()
	c.nextSubID++
	subID := c.nextSubID
	c.subscribers[subID] = sub
	c.mu.Unlock()

	go func() {
		<-ctx.Done()

		c.mu.Lock()
		existing, ok := c.subscribers[subID]
		if ok {
			delete(c.subscribers, subID)
		}
		c.mu.Unlock()

		if ok {
			// Because existing was removed from c.subscribers under c.mu before
			// waiting, no future emitter can snapshot it or call existing.wg.Add.
			// Because ctx is already done, every in-flight deliverOne exits
			// promptly via <-sub.ctx.Done() (or completes a non-blocking write),
			// so Wait cannot hang and close(existing.ch) never races a send.
			existing.wg.Wait()
			close(existing.ch)
		}
	}()

	return sub.ch, nil
}

// EmitEvent marshals result into a successful WebSocketNotification matching
// desc and delivers it to all matching active subscribers.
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

// EmitRawEvent delivers a pre-constructed Event to all active subscribers
// whose filter matches desc. Subscriber snapshotting happens under c.mu, while
// blocking delivery executes after releasing c.mu so a full subscriber buffer
// never deadlocks client state access.
func (c *Client) EmitRawEvent(desc types.EventDescription, event types.Event) {
	c.mu.Lock()
	deliveries := c.snapshotEventDeliveriesLocked(desc, event)
	c.mu.Unlock()

	deliverEvents(deliveries)
}

func (c *Client) prepareEventDeliveriesLocked(desc types.EventDescription, result any) []eventDelivery {
	raw, err := json.Marshal(result)
	if err != nil {
		return nil
	}

	return c.snapshotEventDeliveriesLocked(desc, types.Event{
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

// snapshotEventDeliveriesLocked collects every active matching subscriber under
// c.mu, allocates a per-subscriber deep copy of event, and increments sub.wg
// before returning so callers can release c.mu and deliver without racing
// teardown.
func (c *Client) snapshotEventDeliveriesLocked(desc types.EventDescription, event types.Event) []eventDelivery {
	key := desc.String()
	var deliveries []eventDelivery
	for _, sub := range c.subscribers {
		if len(sub.filter) > 0 {
			if _, ok := sub.filter[key]; !ok {
				continue
			}
		}
		sub.wg.Add(1)
		deliveries = append(deliveries, eventDelivery{
			sub:   sub,
			event: cloneEvent(event),
		})
	}
	return deliveries
}

// deliverEvents performs blocking delivery to all snapshotted subscribers
// outside c.mu. Multiple subscribers are delivered concurrently so one stalled
// consumer cannot delay delivery or teardown for another subscriber.
func deliverEvents(deliveries []eventDelivery) {
	if len(deliveries) == 0 {
		return
	}
	if len(deliveries) == 1 {
		deliverOne(deliveries[0])
		return
	}
	var wg sync.WaitGroup
	wg.Add(len(deliveries))
	for _, d := range deliveries {
		go func(d eventDelivery) {
			defer wg.Done()
			deliverOne(d)
		}(d)
	}
	wg.Wait()
}

func deliverOne(d eventDelivery) {
	defer d.sub.wg.Done()

	// Single deliberate deviation from the real free-go client (client/events.go):
	// free-go's listener goroutine sends unconditionally on its 10-slot channel
	// and can block forever on a stalled consumer, whereas the mock aborts
	// delivery when that subscription's context is canceled. A fake that hangs
	// the test suite forever is worse than one that drops a delivery during
	// teardown, and the provider's waiter always drains its channel, so this
	// deviation is unobservable in real use.
	select {
	case d.sub.ch <- d.event:
	case <-d.sub.ctx.Done():
	}
}
