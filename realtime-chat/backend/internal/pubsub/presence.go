package pubsub

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// DefaultPresenceTTL is the expiration applied to Redis presence keys.
	// Active WebSocket connections renew their keys roughly every TTL/3.
	DefaultPresenceTTL = 45 * time.Second
	DefaultKeyPrefix   = "realtime-chat:presence"
)

// PresenceTracker tracks online status for users across one or more server instances.
type PresenceTracker interface {
	// Touch registers or renews an active connection lease with an expiring TTL.
	// cameOnline is true when the user transitions from offline to online.
	Touch(ctx context.Context, userID int64, connID string) (cameOnline bool, err error)
	// Untouch removes a specific connection lease when a socket disconnects.
	// wentOffline is true when the user has no other active connection leases left.
	Untouch(ctx context.Context, userID int64, connID string) (wentOffline bool, err error)
	// IsOnline reports whether userID currently has an unexpired presence key.
	IsOnline(ctx context.Context, userID int64) (bool, error)
	// OnlineMap batch-queries online status for userIDs.
	OnlineMap(ctx context.Context, userIDs []int64) (map[int64]bool, error)
	// TTL returns the configured key expiration duration.
	TTL() time.Duration
}

// RedisPresence tracks online status using expiring Redis keys:
//   - <prefix>:conn:<userID>:<connID> (SET "1" PX ttl) per live WebSocket connection
//   - <prefix>:user:<userID>          (SET "1" PX ttl) for O(N) MGET status lookups
//
// If a server crashes without running Untouch, both keys expire automatically in Redis.
type RedisPresence struct {
	client *redis.Client
	prefix string
	ttl    time.Duration
}

// NewRedisPresence creates a Redis-backed PresenceTracker using expiring keys.
func NewRedisPresence(client *redis.Client, ttl time.Duration, keyPrefix ...string) *RedisPresence {
	if ttl <= 0 {
		ttl = DefaultPresenceTTL
	}
	prefix := DefaultKeyPrefix
	if len(keyPrefix) > 0 && strings.TrimSpace(keyPrefix[0]) != "" {
		prefix = strings.TrimSpace(keyPrefix[0])
	}
	return &RedisPresence{
		client: client,
		prefix: prefix,
		ttl:    ttl,
	}
}

func (p *RedisPresence) TTL() time.Duration {
	return p.ttl
}

// UserKey returns the Redis key storing userID's expiring online status.
func (p *RedisPresence) UserKey(userID int64) string {
	return p.prefix + ":user:" + strconv.FormatInt(userID, 10)
}

// ConnKey returns the Redis key storing a single WebSocket connection's expiring lease.
func (p *RedisPresence) ConnKey(userID int64, connID string) string {
	return p.prefix + ":conn:" + strconv.FormatInt(userID, 10) + ":" + connID
}

func (p *RedisPresence) connPattern(userID int64) string {
	return p.prefix + ":conn:" + strconv.FormatInt(userID, 10) + ":*"
}

// redisTouchScript atomically records/renews both the per-connection lease key
// and the user-level lookup key with PX millisecond TTL, returning 1 if the user
// transitioned from offline to online.
var redisTouchScript = redis.NewScript(`
local existed = redis.call('EXISTS', KEYS[1])
redis.call('SET', KEYS[2], '1', 'PX', ARGV[1])
redis.call('SET', KEYS[1], '1', 'PX', ARGV[1])
if existed == 0 then
	return 1
end
return 0
`)

// redisUntouchScript atomically deletes a disconnected socket's lease key and
// deletes the user-level presence key only if no other connection leases remain.
var redisUntouchScript = redis.NewScript(`
redis.call('DEL', KEYS[2])
local cursor = '0'
repeat
	local res = redis.call('SCAN', cursor, 'MATCH', ARGV[1], 'COUNT', 25)
	cursor = res[1]
	if #res[2] > 0 then
		return 0
	end
until cursor == '0'
return redis.call('DEL', KEYS[1])
`)

func (p *RedisPresence) Touch(ctx context.Context, userID int64, connID string) (bool, error) {
	if userID <= 0 || strings.TrimSpace(connID) == "" {
		return false, fmt.Errorf("invalid presence touch userID=%d connID=%q", userID, connID)
	}
	ttlMs := max(p.ttl.Milliseconds(), 1)
	res, err := redisTouchScript.Run(
		ctx,
		p.client,
		[]string{p.UserKey(userID), p.ConnKey(userID, connID)},
		ttlMs,
	).Int64()
	if err != nil {
		return false, fmt.Errorf("redis presence touch: %w", err)
	}
	return res == 1, nil
}

func (p *RedisPresence) Untouch(ctx context.Context, userID int64, connID string) (bool, error) {
	if userID <= 0 || strings.TrimSpace(connID) == "" {
		return false, nil
	}
	res, err := redisUntouchScript.Run(
		ctx,
		p.client,
		[]string{p.UserKey(userID), p.ConnKey(userID, connID)},
		p.connPattern(userID),
	).Int64()
	if err != nil {
		return false, fmt.Errorf("redis presence untouch: %w", err)
	}
	return res > 0, nil
}

func (p *RedisPresence) IsOnline(ctx context.Context, userID int64) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	n, err := p.client.Exists(ctx, p.UserKey(userID)).Result()
	if err != nil {
		return false, fmt.Errorf("redis presence exists: %w", err)
	}
	return n > 0, nil
}

func (p *RedisPresence) OnlineMap(ctx context.Context, userIDs []int64) (map[int64]bool, error) {
	result := make(map[int64]bool, len(userIDs))
	if len(userIDs) == 0 {
		return result, nil
	}

	uniqueIDs := make([]int64, 0, len(userIDs))
	keys := make([]string, 0, len(userIDs))
	for _, id := range userIDs {
		if id <= 0 {
			continue
		}
		if _, seen := result[id]; seen {
			continue
		}
		result[id] = false
		uniqueIDs = append(uniqueIDs, id)
		keys = append(keys, p.UserKey(id))
	}
	if len(keys) == 0 {
		return result, nil
	}

	vals, err := p.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("redis presence mget: %w", err)
	}
	for i, v := range vals {
		if v != nil {
			result[uniqueIDs[i]] = true
		}
	}
	return result, nil
}

// MemoryPresence implements PresenceTracker in process memory with expiring lease timestamps.
type MemoryPresence struct {
	ttl time.Duration
	now func() time.Time

	mu     sync.Mutex
	leases map[int64]map[string]time.Time
}

// NewMemoryPresence creates an expiring in-memory PresenceTracker for single-node mode.
func NewMemoryPresence(ttl time.Duration) *MemoryPresence {
	if ttl <= 0 {
		ttl = DefaultPresenceTTL
	}
	return &MemoryPresence{
		ttl:    ttl,
		now:    time.Now,
		leases: make(map[int64]map[string]time.Time),
	}
}

func (p *MemoryPresence) TTL() time.Duration {
	return p.ttl
}

func (p *MemoryPresence) pruneUserLocked(userID int64, now time.Time) bool {
	conns := p.leases[userID]
	for cid, exp := range conns {
		if !exp.After(now) {
			delete(conns, cid)
		}
	}
	if len(conns) == 0 {
		delete(p.leases, userID)
		return false
	}
	return true
}

func (p *MemoryPresence) Touch(_ context.Context, userID int64, connID string) (bool, error) {
	if userID <= 0 || strings.TrimSpace(connID) == "" {
		return false, fmt.Errorf("invalid presence touch userID=%d connID=%q", userID, connID)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	wasOnline := p.pruneUserLocked(userID, now)
	conns := p.leases[userID]
	if conns == nil {
		conns = make(map[string]time.Time)
		p.leases[userID] = conns
	}
	conns[connID] = now.Add(p.ttl)
	return !wasOnline, nil
}

func (p *MemoryPresence) Untouch(_ context.Context, userID int64, connID string) (bool, error) {
	if userID <= 0 || strings.TrimSpace(connID) == "" {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	wasOnline := p.pruneUserLocked(userID, now)
	if !wasOnline {
		return false, nil
	}
	conns := p.leases[userID]
	delete(conns, connID)
	stillOnline := p.pruneUserLocked(userID, now)
	return !stillOnline, nil
}

func (p *MemoryPresence) IsOnline(_ context.Context, userID int64) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pruneUserLocked(userID, p.now()), nil
}

func (p *MemoryPresence) OnlineMap(_ context.Context, userIDs []int64) (map[int64]bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	res := make(map[int64]bool, len(userIDs))
	for _, id := range userIDs {
		if id <= 0 {
			continue
		}
		res[id] = p.pruneUserLocked(id, now)
	}
	return res, nil
}
