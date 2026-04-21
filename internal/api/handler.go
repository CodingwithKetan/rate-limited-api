package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"rate-limited-api/internal/ratelimiter"
	"rate-limited-api/internal/statsstore"
)

// Handler holds the dependencies for all HTTP endpoints.
type Handler struct {
	rl    *ratelimiter.RateLimiter
	store *statsstore.Store
	log   *slog.Logger
}

// New creates a Handler.
func New(rl *ratelimiter.RateLimiter, store *statsstore.Store, log *slog.Logger) *Handler {
	return &Handler{rl: rl, store: store, log: log}
}

// ──────────────────────────────────────────────
// Request bodies / response shapes
// ──────────────────────────────────────────────

type requestBody struct {
	UserID  string `json:"user_id"`
	Payload any    `json:"payload"`
}

type requestOK struct {
	Success           bool   `json:"success"`
	UserID            string `json:"user_id"`
	Message           string `json:"message"`
	RequestsRemaining int    `json:"requests_remaining"`
}

type errorResp struct {
	Error        string `json:"error"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`
}

type statsResp struct {
	Users []*statsstore.Stats `json:"users"`
}

// ──────────────────────────────────────────────
// POST /request
// ──────────────────────────────────────────────

func (h *Handler) HandleRequest(w http.ResponseWriter, r *http.Request) {
	var body requestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResp{Error: "invalid JSON body"})
		return
	}
	if body.UserID == "" {
		writeJSON(w, http.StatusBadRequest, errorResp{Error: "user_id is required"})
		return
	}

	ctx := r.Context()
	result, err := h.rl.Allow(ctx, body.UserID)
	if err != nil {
		h.log.Error("rate limit check failed", "user_id", body.UserID, "err", err)
		writeJSON(w, http.StatusInternalServerError, errorResp{Error: "internal error"})
		return
	}

	// Record stats in the background so it does not add latency to the response.
	// We use a detached context so that a cancelled request context does not
	// prevent the write from completing.
	go func() {
		if recErr := h.store.RecordRequest(context.Background(), body.UserID, result.Allowed); recErr != nil {
			h.log.Warn("failed to record stats", "user_id", body.UserID, "err", recErr)
		}
	}()

	setRateLimitHeaders(w, h.rl.Limit(), result)

	if !result.Allowed {
		writeJSON(w, http.StatusTooManyRequests, errorResp{
			Error:        fmt.Sprintf("rate limit exceeded: max %d requests per %s", h.rl.Limit(), h.rl.Window()),
			RetryAfterMs: result.RetryAfterMs,
		})
		return
	}

	writeJSON(w, http.StatusOK, requestOK{
		Success:           true,
		UserID:            body.UserID,
		Message:           "request processed successfully",
		RequestsRemaining: result.Remaining,
	})
}

// ──────────────────────────────────────────────
// GET /stats[?user_id=xxx]
// ──────────────────────────────────────────────

func (h *Handler) HandleStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if uid := r.URL.Query().Get("user_id"); uid != "" {
		st, err := h.store.GetStats(ctx, uid)
		if err != nil {
			h.log.Error("get stats failed", "user_id", uid, "err", err)
			writeJSON(w, http.StatusInternalServerError, errorResp{Error: "internal error"})
			return
		}
		if st == nil {
			writeJSON(w, http.StatusNotFound, errorResp{Error: "user not found"})
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}

	all, err := h.store.GetAllStats(ctx)
	if err != nil {
		h.log.Error("get all stats failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorResp{Error: "internal error"})
		return
	}
	if all == nil {
		all = []*statsstore.Stats{}
	}
	writeJSON(w, http.StatusOK, statsResp{Users: all})
}

// ──────────────────────────────────────────────
// GET /health
// ──────────────────────────────────────────────

func (h *Handler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ──────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────

func setRateLimitHeaders(w http.ResponseWriter, limit int, r ratelimiter.Result) {
	w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", limit))
	if r.Allowed {
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", r.Remaining))
	} else {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", fmt.Sprintf("%d", r.RetryAfterMs/1000+1))
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// Headers are already sent; nothing useful we can do.
		_ = err
	}
}
