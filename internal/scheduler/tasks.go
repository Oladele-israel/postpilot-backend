package scheduler

// ─────────────────────────────────────────────────────────────────────────────
// TASK DEFINITIONS
// ─────────────────────────────────────────────────────────────────────────────
// Single source of truth for every background task type in the system.
//
// Conventions used throughout this package:
//   - Task type strings: "domain:action"  e.g. "post:publish"
//   - Payloads carry ONLY IDs — never full structs. The worker always
//     re-fetches from the DB so it works with fresh data and never
//     publishes stale content.
//   - Payloads are plain JSON-serialisable structs (no time.Time, no funcs).
// ─────────────────────────────────────────────────────────────────────────────

const (
	// TypePublishPost is enqueued for both "publish now" and scheduled posts.
	// For immediate publishing, Asynq delivers it to a worker within milliseconds.
	// For scheduled posts, Asynq holds it in a Redis sorted set until scheduled_at.
	TypePublishPost = "post:publish"
)

// PublishPostPayload is the data stored in Redis with every TypePublishPost task.
// The worker uses PostID to re-fetch the post and UserID to look up OAuth tokens.
type PublishPostPayload struct {
	PostID string `json:"post_id"`
	UserID string `json:"user_id"`
}
