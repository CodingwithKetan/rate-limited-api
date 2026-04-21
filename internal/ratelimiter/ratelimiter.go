package ratelimiter

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/redis/go-redis/v9"
)


const slidingWindowScript = `
local key          = KEYS[1]
local now          = tonumber(ARGV[1])
local window_ms    = tonumber(ARGV[2])
local limit        = tonumber(ARGV[3])
local member       = ARGV[4]

-- Evict entries that have fallen outside the window
redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window_ms)

local count = redis.call('ZCARD', key)

if count >= limit then
    -- Tell the caller how long to wait before the oldest slot frees up
    local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
    local retry_after_ms = window_ms
    if #oldest >= 2 then
        local reset_at = tonumber(oldest[2]) + window_ms
        retry_after_ms = reset_at - now
        if retry_after_ms < 0 then retry_after_ms = 0 end
    end
    return {0, retry_after_ms}
end

redis.call('ZADD', key, now, member)
-- Keep the key alive slightly longer than the window for clean sliding
redis.call('PEXPIRE', key, window_ms + 1000)

return {1, limit - count - 1}
`

// Result is returned by Allow.
type Result struct {
	Allowed      bool
	Remaining    int   // valid when Allowed == true
	RetryAfterMs int64 // valid when Allowed == false
}

// RateLimiter enforces a sliding-window rate limit backed by Redis.
type RateLimiter struct {
	client *redis.Client
	limit  int
	window time.Duration
	script *redis.Script
}

// New creates a RateLimiter that allows at most limit requests per window per user.
func New(client *redis.Client, limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		client: client,
		limit:  limit,
		window: window,
		script: redis.NewScript(slidingWindowScript),
	}
}

func (rl *RateLimiter) Allow(ctx context.Context, userID string) (Result, error) {
	key := fmt.Sprintf("ratelimit:%s", userID)
	now := time.Now().UnixMilli()
	windowMs := rl.window.Milliseconds()

	// Member must be unique across concurrent calls arriving in the same millisecond.
	member := fmt.Sprintf("%d-%d", now, rand.Int64())

	vals, err := rl.script.Run(ctx, rl.client,
		[]string{key},
		now, windowMs, rl.limit, member,
	).Int64Slice()
	if err != nil {
		return Result{}, fmt.Errorf("sliding window script: %w", err)
	}

	if vals[0] == 1 {
		return Result{Allowed: true, Remaining: int(vals[1])}, nil
	}
	return Result{Allowed: false, RetryAfterMs: vals[1]}, nil
}

// Limit returns the configured maximum requests per window.
func (rl *RateLimiter) Limit() int { return rl.limit }

// Window returns the configured time window.
func (rl *RateLimiter) Window() time.Duration { return rl.window }
