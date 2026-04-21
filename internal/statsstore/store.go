package statsstore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

type Stats struct {
	UserID          string    `json:"user_id"`
	TotalRequests   int64     `json:"total_requests"`
	AllowedRequests int64     `json:"allowed_requests"`
	BlockedRequests int64     `json:"blocked_requests"`
	LastRequestAt   time.Time `json:"last_request_at"`
}

// Store records and retrieves per-user request statistics in Redis.
type Store struct {
	client *redis.Client
}

func New(client *redis.Client) *Store {
	return &Store{client: client}
}

// RecordRequest atomically increments the counters for userID.
func (s *Store) RecordRequest(ctx context.Context, userID string, allowed bool) error {
	key := fmt.Sprintf("stats:%s", userID)
	now := time.Now().Unix()

	pipe := s.client.TxPipeline()
	pipe.HIncrBy(ctx, key, "total_requests", 1)
	if allowed {
		pipe.HIncrBy(ctx, key, "allowed_requests", 1)
	} else {
		pipe.HIncrBy(ctx, key, "blocked_requests", 1)
	}
	pipe.HSet(ctx, key, "last_request_at", now)
	// Track the set of known users for listing all stats.
	pipe.SAdd(ctx, "users_seen", userID)
	_, err := pipe.Exec(ctx)
	return err
}

// GetStats returns stats for a single user, or nil if the user is unknown.
func (s *Store) GetStats(ctx context.Context, userID string) (*Stats, error) {
	key := fmt.Sprintf("stats:%s", userID)
	vals, err := s.client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, fmt.Errorf("hgetall %s: %w", key, err)
	}
	if len(vals) == 0 {
		return nil, nil
	}
	return parseStats(userID, vals), nil
}

// GetAllStats returns stats for every user that has made at least one request.
func (s *Store) GetAllStats(ctx context.Context) ([]*Stats, error) {
	userIDs, err := s.client.SMembers(ctx, "users_seen").Result()
	if err != nil {
		return nil, fmt.Errorf("smembers users_seen: %w", err)
	}

	out := make([]*Stats, 0, len(userIDs))
	for _, uid := range userIDs {
		st, err := s.GetStats(ctx, uid)
		if err != nil || st == nil {
			continue
		}
		out = append(out, st)
	}
	return out, nil
}

func parseStats(userID string, h map[string]string) *Stats {
	st := &Stats{UserID: userID}
	if v, ok := h["total_requests"]; ok {
		st.TotalRequests, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := h["allowed_requests"]; ok {
		st.AllowedRequests, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := h["blocked_requests"]; ok {
		st.BlockedRequests, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := h["last_request_at"]; ok {
		ts, _ := strconv.ParseInt(v, 10, 64)
		st.LastRequestAt = time.Unix(ts, 0).UTC()
	}
	return st
}
