package pubsub

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func TestRedisBrokerFanOutAcrossTwoSubscribers(t *testing.T) {
	mr := miniredis.RunT(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c1, err := OpenRedis(ctx, "redis://"+mr.Addr())
	if err != nil {
		t.Fatalf("OpenRedis c1: %v", err)
	}
	defer c1.Close()

	c2, err := OpenRedis(ctx, "redis://"+mr.Addr())
	if err != nil {
		t.Fatalf("OpenRedis c2: %v", err)
	}
	defer c2.Close()

	b1 := NewRedisBroker(c1, "test:events", nil)
	defer b1.Close()
	b2 := NewRedisBroker(c2, "test:events", nil)
	defer b2.Close()

	type delivery struct {
		ids     []int64
		payload string
	}
	ch1 := make(chan delivery, 1)
	ch2 := make(chan delivery, 1)

	if err := b1.Subscribe(ctx, func(ids []int64, raw []byte) {
		ch1 <- delivery{ids: slices.Clone(ids), payload: string(raw)}
	}); err != nil {
		t.Fatalf("b1.Subscribe: %v", err)
	}
	if err := b2.Subscribe(ctx, func(ids []int64, raw []byte) {
		ch2 <- delivery{ids: slices.Clone(ids), payload: string(raw)}
	}); err != nil {
		t.Fatalf("b2.Subscribe: %v", err)
	}

	wantPayload := `{"type":"message.new","content":"hello across redis"}`
	if err := b1.Publish(ctx, []int64{10, 20}, []byte(wantPayload)); err != nil {
		t.Fatalf("b1.Publish: %v", err)
	}

	for name, ch := range map[string]chan delivery{"sub1": ch1, "sub2": ch2} {
		select {
		case got := <-ch:
			if !slices.Equal(got.ids, []int64{10, 20}) || got.payload != wantPayload {
				t.Fatalf("%s unexpected delivery: %+v", name, got)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s delivery", name)
		}
	}
}

func TestMemoryBrokerConcurrentPublishAndClose(t *testing.T) {
	b := NewMemoryBroker()
	ctx := context.Background()

	var (
		mu    sync.Mutex
		count int
	)
	if err := b.Subscribe(ctx, func(ids []int64, payload []byte) {
		mu.Lock()
		count += len(ids)
		mu.Unlock()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	if err := b.Publish(ctx, []int64{1, 2, 3}, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	got := count
	mu.Unlock()
	if got != 3 {
		t.Fatalf("expected count=3, got %d", got)
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Publish(ctx, []int64{1}, []byte(`{}`)); err == nil {
		t.Fatal("expected error publishing to closed MemoryBroker")
	}
}

func TestRedisPresenceExpiringKeysMultiConnectionAndCrashExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	ctx := context.Background()

	client, err := OpenRedis(ctx, "redis://"+mr.Addr())
	if err != nil {
		t.Fatalf("OpenRedis: %v", err)
	}
	defer client.Close()

	ttl := 30 * time.Second
	presence := NewRedisPresence(client, ttl, "test:presence")

	// 1. First connection comes online and sets expiring keys in Redis.
	cameOnline, err := presence.Touch(ctx, 42, "srv1-connA")
	if err != nil {
		t.Fatalf("Touch srv1-connA: %v", err)
	}
	if !cameOnline {
		t.Fatal("expected cameOnline=true for first connection")
	}

	userTTL := mr.TTL(presence.UserKey(42))
	connTTL := mr.TTL(presence.ConnKey(42, "srv1-connA"))
	if userTTL <= 0 || connTTL <= 0 {
		t.Fatalf("expected positive Redis TTLs on presence keys, got userTTL=%v connTTL=%v", userTTL, connTTL)
	}

	// 2. Second connection (e.g. another tab on Server 2) keeps user online (cameOnline=false).
	cameOnline2, err := presence.Touch(ctx, 42, "srv2-connB")
	if err != nil {
		t.Fatalf("Touch srv2-connB: %v", err)
	}
	if cameOnline2 {
		t.Fatal("expected cameOnline=false when user already had an active connection")
	}

	// 3. Disconnecting first connection leaves user online because srv2-connB is still active.
	wentOffline, err := presence.Untouch(ctx, 42, "srv1-connA")
	if err != nil {
		t.Fatalf("Untouch srv1-connA: %v", err)
	}
	if wentOffline {
		t.Fatal("expected wentOffline=false while second connection remains active")
	}
	if online, _ := presence.IsOnline(ctx, 42); !online {
		t.Fatal("expected user 42 to still be online")
	}

	// 4. Simulate Server 2 crashing without calling Untouch: keys must expire automatically after TTL!
	mr.FastForward(ttl + time.Second)

	online, err := presence.IsOnline(ctx, 42)
	if err != nil {
		t.Fatalf("IsOnline after TTL: %v", err)
	}
	if online {
		t.Fatal("expected user 42 to be offline automatically after Redis key TTL expired")
	}

	// 5. Reconnecting after expiry reports cameOnline=true again, and graceful Untouch reports wentOffline=true.
	cameOnline3, err := presence.Touch(ctx, 42, "srv1-connC")
	if err != nil || !cameOnline3 {
		t.Fatalf("expected cameOnline=true after expiry, got %v err=%v", cameOnline3, err)
	}
	m, err := presence.OnlineMap(ctx, []int64{42, 99})
	if err != nil || !m[42] || m[99] {
		t.Fatalf("unexpected OnlineMap: %+v err=%v", m, err)
	}

	wentOffline2, err := presence.Untouch(ctx, 42, "srv1-connC")
	if err != nil || !wentOffline2 {
		t.Fatalf("expected wentOffline=true after last connection closed, got %v err=%v", wentOffline2, err)
	}
}
