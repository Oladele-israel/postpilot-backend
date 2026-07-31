// internal/scheduler/handlers/publish.go
package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler"
	"github.com/hibiken/asynq"
)

// ─────────────────────────────────────────────────────────────────────────────
// PUBLISH HANDLER
// ─────────────────────────────────────────────────────────────────────────────
// This is the function Asynq calls when a TypePublishPost task is ready.
// It runs in a background goroutine, fully outside the HTTP request cycle.
//
// Execution steps:
//   1. Decode task payload
//   2. Fetch post from DB (always fresh — idempotency check included)
//   3. For each target platform on the post:
//      a. Fetch the user's OAuth token + platform user ID from connectors table
//      b. Call the platform API (LinkedIn, etc.)
//      c. Write result to post_publish_results table
//   4. Update post.status to "published" or "failed" based on results
//
// Idempotency:
//   Asynq retries on failure (up to MaxRetry). The guard at step 2
//   (`post.Status == published`) makes this handler safe to run multiple times
//   without double-publishing.
//
// Partial failures:
//   If a post targets LinkedIn + Instagram and LinkedIn succeeds but
//   Instagram fails, we record both results in post_publish_results and
//   mark the post as "failed" so the user can see what happened.
//   On retry, the handler checks post_publish_results and skips platforms
//   that already succeeded (per-platform idempotency).
// ─────────────────────────────────────────────────────────────────────────────

// WorkerPost is the post shape the handler works with.
// We define it here (not importing from posts package) to avoid import cycles.
// The PostRepository.GetPostForWorker method returns this type.
type WorkerPostMedia struct {
	MediaType string
	URL       string
}

type WorkerPost struct {
	ID        string
	UserID    string
	Content   string
	Platforms []string // e.g. ["linkedin", "instagram"]
	Status    string   // matches post_status ENUM values
	Media     []WorkerPostMedia
}

// PublishResult mirrors a row in post_publish_results.
type PublishResult struct {
	Platform       string
	Status         string // "success" | "failed"
	PlatformPostID string // returned by the platform API on success
	ErrorMessage   string // set on failure
	AttemptedAt    time.Time
}

// ─────────────────────────────────────────────────────────────────────────────
// INTERFACES — defined here (consumer side), implemented elsewhere
// ─────────────────────────────────────────────────────────────────────────────

// PostRepository is the minimal DB surface the handler needs.
// The concrete implementation is in internal/posts/repository.go.
// Keeping this interface here avoids importing the posts package.
type PostRepository interface {
	// GetPostForWorker fetches a post by ID without a userID filter.
	// The worker is a trusted internal process — no auth needed.
	GetPostForWorker(ctx context.Context, postID string) (*WorkerPost, error)

	// UpdatePostStatus sets the post's status column.
	UpdatePostStatus(ctx context.Context, postID string, status string) error

	// SavePublishResult writes one row to post_publish_results.
	SavePublishResult(ctx context.Context, postID string, result PublishResult) error

	// GetPublishResults returns existing results for a post (for retry dedup).
	GetPublishResults(ctx context.Context, postID string) ([]PublishResult, error)
}

// ConnectionRepository looks up the user's social connection (OAuth token + platform user ID).
// The concrete implementation is in internal/auth or internal/connectors — wherever
// your social_connections table is queried.
type ConnectionRepository interface {
	// GetConnection returns the access token and platform user ID for a user+platform pair.
	// Returns an error if the connection doesn't exist or the token has expired.
	GetConnection(ctx context.Context, userID, platform string) (accessToken, platformUserID string, err error)
}

// SocialPublisher is the interface each platform adapter must satisfy.
// Returns the platform's post ID on success (stored in post_publish_results).
type SocialPublisher interface {
	Platform() string
	Publish(ctx context.Context, post *WorkerPost, accessToken, platformUserID string) (platformPostID string, err error)
}

// ─────────────────────────────────────────────────────────────────────────────
// HANDLER
// ─────────────────────────────────────────────────────────────────────────────

// PublishHandler is the Asynq task handler for TypePublishPost.
type PublishHandler struct {
	posts       PostRepository
	connections ConnectionRepository
	publishers  map[string]SocialPublisher // keyed by platform name
	logger      *slog.Logger
}

// NewPublishHandler wires up the handler. publishers is a slice so callers
// don't have to build the map themselves.
func NewPublishHandler(
	posts PostRepository,
	connections ConnectionRepository,
	publishers []SocialPublisher,
	logger *slog.Logger,
) *PublishHandler {
	pm := make(map[string]SocialPublisher, len(publishers))
	for _, p := range publishers {
		pm[p.Platform()] = p
	}
	return &PublishHandler{
		posts:       posts,
		connections: connections,
		publishers:  pm,
		logger:      logger,
	}
}

// Handle is called by Asynq when a TypePublishPost task is ready.
func (h *PublishHandler) Handle(ctx context.Context, t *asynq.Task) error {
	// ── 1. Decode payload ────────────────────────────────────────────────────
	var p scheduler.PublishPostPayload
	if err := json.Unmarshal(t.Payload(), &p); err != nil {
		// Bad payload will never succeed on retry — skip it.
		return fmt.Errorf("%w: decode payload: %v", asynq.SkipRetry, err)
	}

	log := h.logger.With("post_id", p.PostID, "user_id", p.UserID)
	log.Info("publish task started")

	// ── 2. Fetch post (always fresh) ─────────────────────────────────────────
	post, err := h.posts.GetPostForWorker(ctx, p.PostID)
	if err != nil {
		log.Error("post not found", "err", err)
		// Post missing → skip retry; nothing will change.
		return fmt.Errorf("%w: post not found: %v", asynq.SkipRetry, err)
	}

	// ── 3. Idempotency guard ─────────────────────────────────────────────────
	if post.Status == "published" {
		log.Info("post already published — skipping")
		return nil
	}
	if post.Status == "cancelled" {
		log.Info("post was cancelled — skipping")
		return nil
	}

	// ── 4. Load existing results for per-platform retry dedup ────────────────
	existingResults, err := h.posts.GetPublishResults(ctx, p.PostID)
	if err != nil {
		log.Warn("could not load existing publish results", "err", err)
		// Non-fatal: worst case we attempt a platform twice (platform API
		// deduplication or idempotency key should catch that).
		existingResults = nil
	}
	alreadySucceeded := make(map[string]bool)
	for _, r := range existingResults {
		if r.Status == "success" {
			alreadySucceeded[r.Platform] = true
		}
	}

	// ── 5. Publish to each target platform ───────────────────────────────────
	var anyFailure bool

	for _, platform := range post.Platforms {
		platformLog := log.With("platform", platform)

		// Skip platforms that already succeeded in a previous attempt.
		if alreadySucceeded[platform] {
			platformLog.Info("platform already published — skipping")
			continue
		}

		result := PublishResult{
			Platform:    platform,
			AttemptedAt: time.Now().UTC(),
		}

		// 5a. Look up the registered publisher for this platform.
		publisher, ok := h.publishers[platform]
		if !ok {
			platformLog.Warn("no publisher registered for platform")
			result.Status = "failed"
			result.ErrorMessage = fmt.Sprintf("no publisher configured for platform: %s", platform)
			anyFailure = true
			_ = h.posts.SavePublishResult(ctx, p.PostID, result)
			continue
		}

		// 5b. Fetch OAuth token + platform user ID from connectors table.
		accessToken, platformUserID, err := h.connections.GetConnection(ctx, p.UserID, platform)
		if err != nil {
			platformLog.Error("failed to get connection", "err", err)
			result.Status = "failed"
			result.ErrorMessage = fmt.Sprintf("no valid connection for %s: %v", platform, err)
			anyFailure = true
			_ = h.posts.SavePublishResult(ctx, p.PostID, result)
			continue
		}

		// 5c. Call the platform API.
		platformPostID, err := publisher.Publish(ctx, post, accessToken, platformUserID)
		if err != nil {
			platformLog.Error("publish failed", "err", err)
			result.Status = "failed"
			result.ErrorMessage = err.Error()
			anyFailure = true
			_ = h.posts.SavePublishResult(ctx, p.PostID, result)
			continue
		}

		// 5d. Record success.
		result.Status = "success"
		result.PlatformPostID = platformPostID
		_ = h.posts.SavePublishResult(ctx, p.PostID, result)
		platformLog.Info("published successfully", "platform_post_id", platformPostID)
	}

	// ── 6. Update post status ────────────────────────────────────────────────
	finalStatus := "published"
	if anyFailure {
		finalStatus = "failed"
	}

	if err := h.posts.UpdatePostStatus(ctx, p.PostID, finalStatus); err != nil {
		log.Error("failed to update post status", "err", err)
		// Return the error so Asynq retries the status update.
		// The per-platform dedup above means platforms won't be double-published.
		return fmt.Errorf("update post status: %w", err)
	}

	log.Info("publish task completed", "final_status", finalStatus)

	// If any platform failed, return an error so Asynq retries the task.
	// The retry will skip succeeded platforms (alreadySucceeded map) and
	// only re-attempt the failed ones.
	if anyFailure {
		return fmt.Errorf("one or more platforms failed — will retry")
	}

	return nil
}
