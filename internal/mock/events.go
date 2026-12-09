package mock

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nikolalohinski/free-go/types"
)

type eventSubscriber struct {
	ch     chan types.Event
	filter map[string]struct{}
	closed bool
}

// ListenEvents subscribes to mock WebSocket events matching any of the
// requested EventDescription filters. When ctx is canceled, the subscriber is
// unregistered and the returned channel is closed safely.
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
		ch:     make(chan types.Event, 64),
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
		if existing, ok := c.subscribers[subID]; ok {
			delete(c.subscribers, subID)
			if !existing.closed {
				existing.closed = true
				close(existing.ch)
			}
		}
		c.mu.Unlock()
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
// whose filter matches desc.
func (c *Client) EmitRawEvent(desc types.EventDescription, event types.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.emitRawEventLocked(desc, event)
}

func (c *Client) emitEventLocked(desc types.EventDescription, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		return
	}

	c.emitRawEventLocked(desc, types.Event{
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

func (c *Client) emitRawEventLocked(desc types.EventDescription, event types.Event) {
	key := desc.String()
	for _, sub := range c.subscribers {
		if sub.closed {
			continue
		}
		if len(sub.filter) > 0 {
			if _, ok := sub.filter[key]; !ok {
				continue
			}
		}
		select {
		case sub.ch <- cloneEvent(event):
		default:
		}
	}
}
