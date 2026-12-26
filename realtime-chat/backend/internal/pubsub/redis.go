package pubsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"
)

type wireEnvelope struct {
	UserIDs       []int64         `json:"user_ids"`
	StartedAtNano int64           `json:"started_at_nano,omitempty"`
	Payload       json.RawMessage `json:"payload"`
}

// RedisBroker implements Broker and TimedBroker over Redis Pub/Sub so multiple
// stateless backend servers can deliver WebSocket events to users regardless of
// which server holds their socket.
type RedisBroker struct {
	client  *redis.Client
	channel string
	logger  *slog.Logger

	mu     sync.Mutex
	closed bool
	subs   []*redis.PubSub
	wg     sync.WaitGroup
}

// NewRedisBroker creates a Broker backed by an existing go-redis client.
// The caller retains ownership of client.Close() so the same pool can also back RedisPresence.
func NewRedisBroker(client *redis.Client, channel string, logger *slog.Logger) *RedisBroker {
	if strings.TrimSpace(channel) == "" {
		channel = DefaultChannel
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &RedisBroker{
		client:  client,
		channel: channel,
		logger:  logger,
	}
}

func (b *RedisBroker) Publish(ctx context.Context, userIDs []int64, payload []byte) error {
	return b.PublishTimed(ctx, userIDs, payload, 0)
}

func (b *RedisBroker) PublishTimed(ctx context.Context, userIDs []int64, payload []byte, startedAtNano int64) error {
	if len(userIDs) == 0 || len(payload) == 0 {
		return nil
	}

	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return ErrBrokerClosed
	}

	raw := json.RawMessage(payload)
	if !json.Valid(payload) {
		quoted, err := json.Marshal(string(payload))
		if err != nil {
			return fmt.Errorf("marshal non-json payload: %w", err)
		}
		raw = quoted
	}

	encoded, err := json.Marshal(wireEnvelope{
		UserIDs:       userIDs,
		StartedAtNano: startedAtNano,
		Payload:       raw,
	})
	if err != nil {
		return fmt.Errorf("marshal redis pubsub envelope: %w", err)
	}

	if err := b.client.Publish(ctx, b.channel, encoded).Err(); err != nil {
		return fmt.Errorf("redis publish: %w", err)
	}
	return nil
}

func (b *RedisBroker) Subscribe(ctx context.Context, handler Handler) error {
	if handler == nil {
		return errors.New("nil pubsub handler")
	}
	return b.SubscribeTimed(ctx, func(userIDs []int64, payload []byte, _ int64) {
		handler(userIDs, payload)
	})
}

// SubscribeTimed confirms the Redis SUBSCRIBE handshake synchronously before spawning
// its background message listener, ensuring zero lost events right after startup.
func (b *RedisBroker) SubscribeTimed(ctx context.Context, handler TimedHandler) error {
	if handler == nil {
		return errors.New("nil pubsub handler")
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ErrBrokerClosed
	}
	ps := b.client.Subscribe(ctx, b.channel)
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		b.mu.Unlock()
		return fmt.Errorf("redis subscribe handshake: %w", err)
	}
	b.subs = append(b.subs, ps)
	b.wg.Add(1)
	b.mu.Unlock()

	msgCh := ps.Channel()
	go func() {
		defer b.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-msgCh:
				if !ok {
					return
				}
				var env wireEnvelope
				if err := json.Unmarshal([]byte(msg.Payload), &env); err != nil {
					b.logger.Warn("ignoring malformed redis pubsub payload", "err", err)
					continue
				}
				if len(env.UserIDs) == 0 || len(env.Payload) == 0 {
					continue
				}
				handler(env.UserIDs, []byte(env.Payload), env.StartedAtNano)
			}
		}
	}()

	return nil
}

func (b *RedisBroker) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	subs := b.subs
	b.subs = nil
	b.mu.Unlock()

	var firstErr error
	for _, ps := range subs {
		if err := ps.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	b.wg.Wait()
	return firstErr
}
