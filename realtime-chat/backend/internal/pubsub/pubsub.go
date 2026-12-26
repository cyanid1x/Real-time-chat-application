// Package pubsub provides real-time event fan-out brokers (in-memory and Redis)
// and online presence trackers backed by expiring Redis keys (with an in-memory
// TTL fallback for single-node local runs without Redis).
package pubsub

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// DefaultChannel is the Redis Pub/Sub channel used to fan out chat events across servers.
const DefaultChannel = "realtime-chat:events"

// Handler delivers a serialized event payload to any locally connected sockets
// belonging to userIDs on a receiving server instance.
type Handler func(userIDs []int64, payload []byte)

// TimedHandler delivers a serialized event payload along with an optional
// monotonic/wall-clock start timestamp (UnixNano) for end-to-end delivery metrics.
type TimedHandler func(userIDs []int64, payload []byte, startedAtNano int64)

// Broker abstracts cross-server real-time event fan-out.
type Broker interface {
	Publish(ctx context.Context, userIDs []int64, payload []byte) error
	Subscribe(ctx context.Context, handler Handler) error
	Close() error
}

// TimedBroker extends Broker with publish/subscribe methods that preserve an
// origin timestamp across in-memory or Redis Pub/Sub hops.
type TimedBroker interface {
	Broker
	PublishTimed(ctx context.Context, userIDs []int64, payload []byte, startedAtNano int64) error
	SubscribeTimed(ctx context.Context, handler TimedHandler) error
}

// OpenRedis parses a redis:// or rediss:// URL and verifies connectivity via PING.
func OpenRedis(ctx context.Context, redisURL string) (*redis.Client, error) {
	trimmed := strings.TrimSpace(redisURL)
	if trimmed == "" {
		return nil, fmt.Errorf("redis URL is empty")
	}
	opts, err := redis.ParseURL(trimmed)
	if err != nil {
		return nil, fmt.Errorf("parse REDIS_URL: %w", err)
	}
	client := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return client, nil
}
