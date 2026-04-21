# Rate-Limited API Service

A production-considerate HTTP API written in **Go** with **Redis**-backed sliding-window rate limiting.

---

## Features

| Feature | Detail |
|---|---|
| Rate limiting | Sliding-window: max **5 requests / user / minute** |
| Concurrency safety | Lua script runs atomically on Redis — no race conditions |
| Stats | Per-user counters: total / allowed / blocked requests |
| Headers | `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After` |
| Observability | Structured JSON logs (Go `log/slog`) |
| Graceful shutdown | 30-second drain on SIGINT / SIGTERM |

---

## Steps to run

### Option A — Docker Compose (recommended)

```bash
docker compose up --build
```

The API is available at `http://localhost:8080`.

### Option B — Local (Go 1.22+ required)

```bash
# 1. Start Redis
docker run -p 6379:6379 redis:7-alpine

# 2. Download dependencies
go mod tidy

# 3. Run
go run .
```

### Environment variables

| Variable | Default | Description |
|---|---|---|
| `PORT` | `8080` | Listening port |
| `REDIS_ADDR` | `localhost:6379` | Redis address |
| `REDIS_PASSWORD` | _(empty)_ | Redis password |

---

## API

### `POST /request`

Accepts a request from a user. Returns `429 Too Many Requests` when the rate limit is exceeded.

**Request body**
```json
{ "user_id": "alice", "payload": { "any": "data" } }
```

**200 OK**
```json
{
  "success": true,
  "user_id": "alice",
  "message": "request processed successfully",
  "requests_remaining": 4
}
```

**429 Too Many Requests**
```json
{
  "error": "rate limit exceeded: max 5 requests per 1m0s",
  "retry_after_ms": 43210
}
```

Response headers always include:
```
X-RateLimit-Limit: 5
X-RateLimit-Remaining: 3
Retry-After: 44          # seconds, only on 429
```

---

### `GET /stats`

Returns aggregated counters for all users.

```bash
curl http://localhost:8080/stats
```

```json
{
  "users": [
    {
      "user_id": "alice",
      "total_requests": 10,
      "allowed_requests": 8,
      "blocked_requests": 2,
      "last_request_at": "2025-01-15T12:00:00Z"
    }
  ]
}
```

Filter to a single user with `?user_id=alice`.

---

### `GET /health`

```json
{ "status": "ok" }
```

---

## Running tests

```bash
# Requires Redis at localhost:6379
go test ./... -v -race
```

The concurrency test (`TestAllow_ConcurrentSafety`) fires 20 goroutines simultaneously for one user and asserts that **exactly 5** are admitted — verifying the Lua script's atomicity guarantee.

---

## Design decisions

### Sliding window via Redis sorted set + Lua

Each request is stored as a member in a sorted set `ratelimit:{user_id}` with its arrival timestamp (milliseconds) as the score. On every call a single Lua script:

1. `ZREMRANGEBYSCORE` — evicts entries older than `now − 60 000 ms`
2. `ZCARD` — counts remaining entries
3. Rejects if `count ≥ limit`, otherwise `ZADD` the new entry

Because Redis executes Lua atomically (single-threaded), no two callers can interleave between the count and the add, which is the classic TOCTOU problem with naïve INCR-based approaches.

**Trade-off vs fixed window:** Sliding window is immune to the burst-at-boundary problem (a user cannot fire 5 at 00:59 and 5 more at 01:01). The cost is O(n) per call on the sorted set (n ≤ limit, so effectively O(1) here).

### Stats recorded asynchronously

`RecordRequest` is called in a detached goroutine with a background context so that a slow Redis write never adds latency to the HTTP response. Stats are best-effort; a Redis failure produces a log warning but does not affect the rate-limit response.

### No external router

Two routes do not justify a dependency. Go 1.22's enhanced `ServeMux` handles `METHOD /path` patterns natively.

---

## Limitations

| Limitation | Impact | Mitigation with more time |
|---|---|---|
| Single Redis node | SPOF; network partition drops rate-limit accuracy | Redis Cluster / Sentinel; circuit-breaker that fails open |
| Stats goroutine fire-and-forget | Very rare stat loss on Redis blip | Buffered channel + retry worker |
| No persistence of rate-limit windows across Redis restart | All windows reset on restart | Acceptable for most use cases; Redis AOF mitigates this |
| Fixed limit / window (hardcoded) | Cannot tune per-user tiers without a code change | Load limits from a config map or database |
| No authentication on `/stats` | Any caller can enumerate all user IDs | Add API key or mTLS middleware |

---

## What I would improve with more time

1. **Per-tier limits** — store a `user_tier` map in Redis and look up the limit before calling the rate limiter, enabling different quotas (free / pro / enterprise).
2. **Retry queue** — when a request is rejected, place it on a Redis stream with a TTL equal to `retry_after_ms`; a background worker re-submits it when the window reopens.
3. **Prometheus metrics** — expose `rate_limit_allowed_total`, `rate_limit_blocked_total`, and `redis_latency_ms` histograms for SLO alerting.
4. **Redis Cluster support** — hash-slot-aware client so rate-limit keys shard correctly.
5. **Integration test suite** — spin up Redis via `testcontainers-go` so CI does not require a pre-existing instance.
6. **Azure Container Apps deployment** — `bicep` template with KEDA Redis scaler for autoscaling under load spikes.
