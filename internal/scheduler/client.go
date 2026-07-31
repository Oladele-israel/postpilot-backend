// internal/scheduler/client.go
package scheduler

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
)

// ─────────────────────────────────────────────────────────────────────────────
// CLIENT (producer side)
// ─────────────────────────────────────────────────────────────────────────────
// The Client is the only thing that writes tasks into Redis.
// It is injected into posts.Service via the SchedulerClient interface
// (defined in internal/posts/service.go) so that:
//   a) The posts package never imports the scheduler package (no import cycle).
//   b) Tests can inject a fake without needing Redis.
//
// Queue layout:
//   "critical"  — publish-now requests; user is waiting for 202 response
//   "default"   — scheduled posts; user is not waiting
//   "low"       — future: analytics exports, digest emails, etc.
// ─────────────────────────────────────────────────────────────────────────────

// Client wraps asynq.Client and exposes domain-friendly enqueue methods.
type Client struct {
	inner *asynq.Client
}

// NewClient connects to Redis and returns a ready Client.
// Call Close() when the process shuts down.
func NewClient(redisAddr string) *Client {
	return &Client{
		inner: asynq.NewClient(asynq.RedisClientOpt{Addr: redisAddr}),
	}
}

// Close releases the underlying Redis connection pool.
func (c *Client) Close() error {
	return c.inner.Close()
}

// EnqueuePublishNow enqueues a post for immediate publishing.
// The task is routed to the "critical" queue so an idle worker picks it up
// within milliseconds. Used by the POST /posts/{id}/publish endpoint.
func (c *Client) EnqueuePublishNow(postID, userID string) error {
	payload, err := json.Marshal(PublishPostPayload{PostID: postID, UserID: userID})
	if err != nil {
		return fmt.Errorf("scheduler: marshal payload: %w", err)
	}

	_, err = c.inner.Enqueue(
		asynq.NewTask(TypePublishPost, payload),
		asynq.Queue("critical"),
		asynq.MaxRetry(3),
		// Unique prevents double-enqueue if the endpoint is called twice
		// before the worker processes the first task.
		asynq.Unique(10*time.Minute),
	)
	if err != nil {
		return fmt.Errorf("scheduler: enqueue publish-now task: %w", err)
	}
	return nil
}

// EnqueuePublishAt schedules a post to be published at a specific future time.
// Asynq stores the task in a Redis sorted set scored by the Unix timestamp of
// scheduledAt. The worker server polls that set and delivers the task once the
// clock passes the scheduled time (~5s precision).
//
// Always call this AFTER the post has been saved to the DB so the worker
// never encounters a task that points to a non-existent post.
func (c *Client) EnqueuePublishAt(postID, userID string, scheduledAt time.Time) error {
	payload, err := json.Marshal(PublishPostPayload{PostID: postID, UserID: userID})
	if err != nil {
		return fmt.Errorf("scheduler: marshal payload: %w", err)
	}

	_, err = c.inner.Enqueue(
		asynq.NewTask(TypePublishPost, payload),
		asynq.Queue("default"),
		asynq.MaxRetry(3),
		asynq.ProcessAt(scheduledAt),
		// Unique key scoped to this post — prevents duplicate tasks if
		// the user edits and re-saves the post before it fires.
		asynq.Unique(time.Until(scheduledAt)+10*time.Minute),
	)
	if err != nil {
		return fmt.Errorf("scheduler: enqueue scheduled task for post %s: %w", postID, err)
	}
	return nil
}
