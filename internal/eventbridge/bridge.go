// Package eventbridge forwards hub input to the shared event bus without
// becoming a second reader of the raw hardware stream.
package eventbridge

import (
	"context"
	"log"
	"sync"

	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/input"
)

// Bridge owns one synchronously registered hub subscription.
type Bridge struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// Start registers before returning, so callers can immediately publish input.
func Start(ctx context.Context, hub *input.Hub, bus *events.Bus, source string, lg *log.Logger) (*Bridge, error) {
	if lg == nil {
		lg = log.Default()
	}
	ctx, cancel := context.WithCancel(ctx)
	sub, err := hub.Subscribe(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	b := &Bridge{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(b.done)
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.Events:
				if !ok {
					if ctx.Err() == nil {
						lg.Printf("[yass] input event forwarding stopped unexpectedly for %s (source closed or subscriber disconnected): %v", source, sub.Err())
					}
					return
				}
				bus.Publish(events.Event{Type: events.TypeButton, Source: source, Data: ev})
			}
		}
	}()
	return b, nil
}

// Close cancels and joins the forwarding worker. It is idempotent.
func (b *Bridge) Close() {
	b.once.Do(b.cancel)
	<-b.done
}
