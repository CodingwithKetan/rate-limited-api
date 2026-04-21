package ratelimiter_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"rate-limited-api/internal/ratelimiter"
)

// These tests require a real Redis instance at localhost:6379.
// Run with: go test ./internal/ratelimiter/... -v

func newTestClient(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func flushTestKey(t *testing.T, rdb *redis.Client, userID string) {
	t.Helper()
	rdb.Del(context.Background(), "ratelimit:"+userID)
}

func TestAllow_UnderLimit(t *testing.T) {
	rdb := newTestClient(t)
	rl := ratelimiter.New(rdb, 5, time.Minute)
	uid := "test-under-" + t.Name()
	flushTestKey(t, rdb, uid)

	for i := 0; i < 5; i++ {
		res, err := rl.Allow(context.Background(), uid)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Allowed {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
}

func TestAllow_ExceedLimit(t *testing.T) {
	rdb := newTestClient(t)
	rl := ratelimiter.New(rdb, 5, time.Minute)
	uid := "test-exceed-" + t.Name()
	flushTestKey(t, rdb, uid)

	for i := 0; i < 5; i++ {
		rl.Allow(context.Background(), uid) //nolint
	}

	res, err := rl.Allow(context.Background(), uid)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Allowed {
		t.Fatal("6th request should be blocked")
	}
	if res.RetryAfterMs <= 0 {
		t.Fatal("RetryAfterMs should be positive")
	}
}

func TestAllow_ConcurrentSafety(t *testing.T) {
	rdb := newTestClient(t)
	rl := ratelimiter.New(rdb, 5, time.Minute)
	uid := "test-concurrent-" + t.Name()
	flushTestKey(t, rdb, uid)

	const goroutines = 20
	allowed := make([]bool, goroutines)
	var wg sync.WaitGroup

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, _ := rl.Allow(context.Background(), uid)
			allowed[idx] = res.Allowed
		}(i)
	}
	wg.Wait()

	count := 0
	for _, a := range allowed {
		if a {
			count++
		}
	}
	if count != 5 {
		t.Fatalf("expected exactly 5 allowed, got %d", count)
	}
}
