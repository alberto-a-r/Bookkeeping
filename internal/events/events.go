// Package events is the in-process event bus modules use to react to the core.
package events

import (
	"context"
	"log/slog"
	"sync"
)

// Event names emitted by the core and modules.
const (
	TransactionCreated = "transaction.created"
	TransactionUpdated = "transaction.updated"
	TransactionDeleted = "transaction.deleted"
	ImportCommitted    = "import.committed"
	PriceUpdated       = "price.updated"
	MonthClosed        = "month.closed"
)

// Event is one notification. Subject is the id of the thing it is about.
type Event struct {
	Name    string
	Subject int64
}

// Handler reacts to an event. It runs synchronously after the write commits.
type Handler func(context.Context, Event)

// Bus delivers events to subscribers. A nil *Bus drops events.
type Bus struct {
	mu   sync.RWMutex
	subs map[string][]Handler
}

func NewBus() *Bus { return &Bus{subs: map[string][]Handler{}} }

func (b *Bus) Subscribe(name string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[name] = append(b.subs[name], h)
}

// Publish calls each subscriber in order. A panicking handler is logged and
// does not stop the others or the caller.
func (b *Bus) Publish(ctx context.Context, e Event) {
	if b == nil {
		return
	}
	b.mu.RLock()
	hs := append([]Handler(nil), b.subs[e.Name]...)
	b.mu.RUnlock()
	for _, h := range hs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("event handler panicked", "event", e.Name, "subject", e.Subject, "panic", r)
				}
			}()
			h(ctx, e)
		}()
	}
}
