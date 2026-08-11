// internal/posts/service.go
package posts

// ─────────────────────────────────────────────────────────────────────────────
//  THE SERVICE LAYER
// ─────────────────────────────────────────────────────────────────────────────
// The service owns all BUSINESS LOGIC:
//   • Validation beyond what struct tags can express (e.g. "is this a future date?")
//   • Authorization checks (e.g. "can this user edit this category?")
//   • Orchestrating multiple repository calls
//   • Deciding status transitions (draft → scheduled → published)
//
// The service NEVER talks to HTTP. It only knows about domain types.
// This means you could reuse the same service for a CLI, a gRPC API,
// or a background worker — the handler wires it to HTTP.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// SchedulerClient is the interface this service uses to enqueue background tasks.
//
// LEARNING NOTE — why define the interface HERE (in the posts package)?
//
//	Go's idiom is "define interfaces at the point of use, not the point of
//	implementation." The posts package declares what it needs; the scheduler
//	package provides it. This means:
//	  a) No import cycle  (posts → scheduler would be fine, but this is cleaner)
//	  b) Tests can inject a fake scheduler with zero Redis dependency
//	  c) If we ever swap Asynq for another queue, only scheduler/client.go changes
type SchedulerClient interface {
	EnqueuePublishNow(postID, userID string) error
	EnqueuePublishAt(postID, userID string, scheduledAt time.Time) error
}

// Service orchestrates post and category business logic.
type Service struct {
	repo      *Repository
	scheduler SchedulerClient
}

// NewService wires the service with its dependencies.
func NewService(repo *Repository, scheduler SchedulerClient) *Service {
	return &Service{repo: repo, scheduler: scheduler}
}

// ══════════════════════════════════════════════════════════════
//  CATEGORY METHODS  (unchanged)
// ══════════════════════════════════════════════════════════════

func (s *Service) GetCategories(ctx context.Context, userID string) ([]*Category, error) {
	return s.repo.GetCategoriesForUser(ctx, userID)
}

func (s *Service) GetCategoryByID(ctx context.Context, id, userID string) (*Category, error) {
	cat, err := s.repo.GetCategoryByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if cat.UserID != nil && *cat.UserID != userID {
		return nil, ErrNotFound
	}
	return cat, nil
}

func (s *Service) CreateCategory(ctx context.Context, userID string, input CreateCategoryInput) (*Category, error) {
	return s.repo.CreateCategory(ctx, userID, input)
}

func (s *Service) UpdateCategory(ctx context.Context, id, userID string, input UpdateCategoryInput) (*Category, error) {
	cat, err := s.repo.GetCategoryByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if cat.UserID == nil {
		return nil, ErrCannotEditSystemCategory
	}
	if *cat.UserID != userID {
		return nil, ErrNotFound
	}
	return s.repo.UpdateCategory(ctx, id, userID, input)
}

func (s *Service) DeleteCategory(ctx context.Context, id, userID string) error {
	cat, err := s.repo.GetCategoryByID(ctx, id)
	if err != nil {
		return err
	}
	if cat.UserID == nil {
		return ErrCannotEditSystemCategory
	}
	return s.repo.DeleteCategory(ctx, id, userID)
}

// ══════════════════════════════════════════════════════════════
//  POST METHODS
// ══════════════════════════════════════════════════════════════

// CreatePost saves a new post and, if scheduled_at is provided, enqueues
// an Asynq task so the post is published automatically at that time.
func (s *Service) CreatePost(ctx context.Context, userID string, input CreatePostInput) (*Post, error) {
	// 1. Validate the category exists and is accessible to this user
	_, err := s.GetCategoryByID(ctx, input.CategoryID, userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("category not found or not accessible")
		}
		return nil, err
	}

	// 2. Parse and validate scheduled_at
	var scheduledAt *time.Time
	if input.ScheduledAt != nil {
		t, err := time.Parse(time.RFC3339, *input.ScheduledAt)
		if err != nil {
			return nil, fmt.Errorf("invalid scheduled_at format: use RFC3339 (e.g. 2025-12-01T09:00:00Z)")
		}
		if t.Before(time.Now().Add(1 * time.Minute)) {
			return nil, ErrInvalidScheduleTime
		}
		scheduledAt = &t
	}

	// 3. Persist to DB — must happen before enqueue so the worker never
	//    encounters a task pointing to a non-existent post.
	post, err := s.repo.CreatePost(ctx, userID, input, scheduledAt)
	if err != nil {
		return nil, err
	}

	if len(input.Media) > 0 {
		for _, mediaInput := range input.Media {
			media, err := s.repo.AddMedia(ctx, post.ID, userID, mediaInput)
			if err == nil {
				post.Media = append(post.Media, media)
			}
		}
	}

	// 4. If the post has a schedule time, enqueue it now.
	//    The Asynq task will sit in Redis until scheduledAt arrives.
	if scheduledAt != nil {
		if err := s.scheduler.EnqueuePublishAt(post.ID, userID, *scheduledAt); err != nil {
			// The post is already saved. Log the failure and return the post
			// anyway — a reconciler (or the user retrying) can re-enqueue.
			// Do NOT roll back the post; the user's intent is captured in the DB.
			fmt.Printf("warning: failed to enqueue scheduled task for post %s: %v\n", post.ID, err)
		}
	}

	return post, nil
}

func (s *Service) GetPost(ctx context.Context, id, userID string) (*Post, error) {
	return s.repo.GetPostByID(ctx, id, userID)
}

func (s *Service) ListPosts(ctx context.Context, userID string, f ListPostsFilter) (*PostsPage, error) {
	posts, total, err := s.repo.ListPosts(ctx, userID, f)
	if err != nil {
		return nil, err
	}
	for _, p := range posts {
		media, err := s.repo.GetPostMedia(ctx, p.ID)
		if err == nil {
			p.Media = media
		}
	}
	return &PostsPage{
		Posts:    posts,
		Total:    total,
		Page:     f.Page,
		PageSize: f.PageSize,
		HasMore:  (f.Page * f.PageSize) < total,
	}, nil
}

func (s *Service) UpdatePost(ctx context.Context, id, userID string, input UpdatePostInput) (*Post, error) {
	existing, err := s.repo.GetPostByID(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if existing.Status == StatusPublished || existing.Status == StatusCancelled {
		return nil, ErrPostNotDraft
	}
	if input.CategoryID != nil {
		if _, err := s.GetCategoryByID(ctx, *input.CategoryID, userID); err != nil {
			return nil, fmt.Errorf("category not found or not accessible")
		}
	}
	var scheduledAt *time.Time
	if input.ScheduledAt != nil {
		t, err := time.Parse(time.RFC3339, *input.ScheduledAt)
		if err != nil {
			return nil, fmt.Errorf("invalid scheduled_at format")
		}
		if t.Before(time.Now().Add(1 * time.Minute)) {
			return nil, ErrInvalidScheduleTime
		}
		scheduledAt = &t
	}
	post, err := s.repo.UpdatePost(ctx, id, userID, input, scheduledAt)
	if err != nil {
		return nil, err
	}

	if input.Media != nil {
		_ = s.repo.DeleteAllMediaForPost(ctx, id, userID)
		var mediaItems []*PostMedia
		for _, mediaInput := range input.Media {
			media, err := s.repo.AddMedia(ctx, id, userID, mediaInput)
			if err == nil {
				mediaItems = append(mediaItems, media)
			}
		}
		post.Media = mediaItems
	}

	if scheduledAt != nil {
		if err := s.scheduler.EnqueuePublishAt(post.ID, userID, *scheduledAt); err != nil {
			fmt.Printf("warning: failed to enqueue scheduled task for post %s: %v\n", post.ID, err)
		}
	}

	return post, nil
}

func (s *Service) DeletePost(ctx context.Context, id, userID string) error {
	return s.repo.DeletePost(ctx, id, userID)
}

// ── Media ─────────────────────────────────────────────────────

func (s *Service) AddMedia(ctx context.Context, postID, userID string, input AddMediaInput) (*PostMedia, error) {
	return s.repo.AddMedia(ctx, postID, userID, input)
}

func (s *Service) DeleteMedia(ctx context.Context, mediaID, postID, userID string) error {
	return s.repo.DeleteMedia(ctx, mediaID, postID, userID)
}

// ── Publish ───────────────────────────────────────────────────

// PublishNow marks the post as scheduled and immediately enqueues a background
// task. The HTTP handler returns 202 Accepted; the worker does the actual
// LinkedIn API call asynchronously.
//
// Status flow:
//
//	draft/scheduled → (this method) → status=scheduled, task in Redis
//	→ (worker succeeds) → status=published
//	→ (worker fails all retries) → status=failed
func (s *Service) PublishNow(ctx context.Context, id, userID string) (*Post, error) {
	post, err := s.repo.GetPostByID(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if post.Status == StatusPublished {
		return nil, fmt.Errorf("post is already published")
	}
	if post.Status == StatusCancelled {
		return nil, fmt.Errorf("post is cancelled and cannot be published")
	}

	// Mark as scheduled in the DB first — this is what the UI shows the user.
	if err := s.repo.UpdatePostStatus(ctx, id, StatusScheduled); err != nil {
		return nil, fmt.Errorf("failed to mark post as scheduled: %w", err)
	}

	// Enqueue the task. Asynq delivers it to the "critical" queue immediately.
	if err := s.scheduler.EnqueuePublishNow(id, userID); err != nil {
		// Roll back the status change so the user can retry.
		_ = s.repo.UpdatePostStatus(ctx, id, post.Status)
		return nil, fmt.Errorf("failed to enqueue publish task: %w", err)
	}

	post.Status = StatusScheduled
	return post, nil
}

// CancelPost cancels a scheduled or draft post.
// If the post has an Asynq task in Redis, the worker's idempotency guard
// (checking status == cancelled) will skip it when it fires.
func (s *Service) CancelPost(ctx context.Context, id, userID string) (*Post, error) {
	post, err := s.repo.GetPostByID(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if post.Status == StatusPublished {
		return nil, fmt.Errorf("cannot cancel a post that has already been published")
	}
	if err := s.repo.UpdatePostStatus(ctx, id, StatusCancelled); err != nil {
		return nil, err
	}
	post.Status = StatusCancelled
	return post, nil
}
