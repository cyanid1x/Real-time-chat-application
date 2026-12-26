package pubsub

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ErrBrokerClosed is returned when publishing or subscribing on a closed Broker.
var ErrBrokerClosed = errors.New("pubsub broker is closed")

// MemoryBroker is a thread-safe in-process Broker used when REDIS_URL is not set.
type MemoryBroker struct {
	mu       sync.RWMutex
	closed   bool
	handlers []TimedHandler
}

// NewMemoryBroker returns a ready-to-use in-memory pub/sub broker.
func NewMemoryBroker() *MemoryBroker {
	return &MemoryBroker{}
}

func (b *MemoryBroker) Subscribe(ctx context.Context, handler Handler) error {
	if handler == nil {
		return errors.New("nil pubsub handler")
	}
	return b.SubscribeTimed(ctx, func(userIDs []int64, payload []byte, _ int64) {
		handler(userIDs, payload)
	})
}

func (b *MemoryBroker) SubscribeTimed(_ context.Context, handler TimedHandler) error {
	if handler == nil {
		return errors.New("nil pubsub handler")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBrokerClosed
	}
	b.handlers = append(b.handlers, handler)
	return nil
}

func (b *MemoryBroker) Publish(ctx context.Context, userIDs []int64, payload []byte) error {
	return b.PublishTimed(ctx, userIDs, payload, 0)
}

func (b *MemoryBroker) PublishTimed(_ context.Context, userIDs []int64, payload []byte, startedAtNano int64) error {
	if len(userIDs) == 0 || len(payload) == 0 {
		return nil
	}

	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return ErrBrokerClosed
	}
	subs := slices.Clone(b.handlers)
	b.mu.RUnlock()

	idsCopy := slices.Clone(userIDs)
	payloadCopy := slices.Clone(payload)
	for _, fn := range subs {
		fn(idsCopy, payloadCopy, startedAtNano)
	}
	return nil
}

func (b *MemoryBroker) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.handlers = nil
	return nil
}
