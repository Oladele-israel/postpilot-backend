// internal/posts/repository_worker.go
package posts

// ─────────────────────────────────────────────────────────────────────────────
// WORKER-FACING REPOSITORY METHODS
// ─────────────────────────────────────────────────────────────────────────────
// These methods are called by the background worker, NOT by HTTP handlers.
// Key differences from the regular repo methods:
//   - No userID filter: the worker is a trusted internal process
//   - Returns WorkerPost (defined in handlers package via interface) mapped
//     here to the local Post type
//   - Writes to post_publish_results table (separate from the posts table)
//
// We put these in a separate file to keep repository.go focused on
// the HTTP-facing CRUD operations. Same Repository struct — just more methods.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler/handlers"
)

// GetPostForWorker fetches a post by ID without enforcing a userID filter.
// Only the background worker should call this — HTTP handlers use GetPostByID.
func (r *Repository) GetPostForWorker(ctx context.Context, postID string) (*handlers.WorkerPost, error) {
	query := `
		SELECT id, user_id, content, platforms, status
		FROM posts
		WHERE id = $1
		  AND deleted_at IS NULL`

	var (
		id        string
		userID    string
		content   string
		platforms []byte // raw JSONB
		status    string
	)

	err := r.db.QueryRowContext(ctx, query, postID).Scan(
		&id, &userID, &content, &platforms, &status,
	)
	if err != nil {
		return nil, fmt.Errorf("repository: GetPostForWorker %s: %w", postID, err)
	}

	// Unmarshal the JSONB platforms array (e.g. ["linkedin","instagram"])
	var platformList []string
	if err := json.Unmarshal(platforms, &platformList); err != nil {
		return nil, fmt.Errorf("repository: unmarshal platforms for post %s: %w", postID, err)
	}

	// Fetch media
	mediaQuery := `SELECT media_type, url FROM post_media WHERE post_id = $1 ORDER BY display_order ASC`
	rows, err := r.db.QueryContext(ctx, mediaQuery, postID)
	if err != nil {
		return nil, fmt.Errorf("repository: fetch media for worker post %s: %w", postID, err)
	}
	defer rows.Close()

	var mediaItems []handlers.WorkerPostMedia
	for rows.Next() {
		var m handlers.WorkerPostMedia
		if err := rows.Scan(&m.MediaType, &m.URL); err != nil {
			return nil, fmt.Errorf("repository: scan media for worker post %s: %w", postID, err)
		}
		mediaItems = append(mediaItems, m)
	}

	return &handlers.WorkerPost{
		ID:        id,
		UserID:    userID,
		Content:   content,
		Platforms: platformList,
		Status:    status,
		Media:     mediaItems,
	}, nil
}

// SavePublishResult inserts one row into post_publish_results.
// Called once per platform after each publish attempt (success or failure).
func (r *Repository) SavePublishResult(ctx context.Context, postID string, result handlers.PublishResult) error {
	query := `
		INSERT INTO post_publish_results
			(post_id, platform, status, platform_post_id, error_message, attempted_at)
		VALUES
			($1, $2, $3, $4, $5, $6)`

	var platformPostID *string
	if result.PlatformPostID != "" {
		platformPostID = &result.PlatformPostID
	}
	var errorMessage *string
	if result.ErrorMessage != "" {
		errorMessage = &result.ErrorMessage
	}

	attemptedAt := result.AttemptedAt
	if attemptedAt.IsZero() {
		attemptedAt = time.Now().UTC()
	}

	_, err := r.db.ExecContext(ctx, query,
		postID,
		result.Platform,
		result.Status,
		platformPostID,
		errorMessage,
		attemptedAt,
	)
	if err != nil {
		return fmt.Errorf("repository: SavePublishResult post=%s platform=%s: %w",
			postID, result.Platform, err)
	}
	return nil
}

// GetPublishResults returns all publish attempts for a post.
// The worker uses this to skip platforms that already succeeded on a previous attempt.
func (r *Repository) GetPublishResults(ctx context.Context, postID string) ([]handlers.PublishResult, error) {
	query := `
		SELECT platform, status, platform_post_id, error_message, attempted_at
		FROM post_publish_results
		WHERE post_id = $1
		ORDER BY attempted_at DESC`

	rows, err := r.db.QueryContext(ctx, query, postID)
	if err != nil {
		return nil, fmt.Errorf("repository: GetPublishResults post=%s: %w", postID, err)
	}
	defer rows.Close()

	var results []handlers.PublishResult
	for rows.Next() {
		var (
			res            handlers.PublishResult
			platformPostID *string
			errorMessage   *string
		)
		if err := rows.Scan(
			&res.Platform,
			&res.Status,
			&platformPostID,
			&errorMessage,
			&res.AttemptedAt,
		); err != nil {
			return nil, fmt.Errorf("repository: scan publish result: %w", err)
		}
		if platformPostID != nil {
			res.PlatformPostID = *platformPostID
		}
		if errorMessage != nil {
			res.ErrorMessage = *errorMessage
		}
		results = append(results, res)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repository: GetPublishResults rows: %w", err)
	}
	return results, nil
}
