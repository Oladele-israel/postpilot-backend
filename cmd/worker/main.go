// cmd/worker/main.go
package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/hibiken/asynq"
	"github.com/joho/godotenv"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/auth"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/auth/providers"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/posts"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler/handlers"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/cache"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/database"
)

// ── postRepoAdapter ───────────────────────────────────────────────────────────
// posts.Repository.UpdatePostStatus takes posts.PostStatus (a typed string enum)
// but handlers.PostRepository declares it with a plain string to avoid an import
// cycle. This adapter sits in main — the only place that imports both packages —
// and does the cast.
type postRepoAdapter struct {
	repo *posts.Repository
}

func (a *postRepoAdapter) GetPostForWorker(ctx context.Context, postID string) (*handlers.WorkerPost, error) {
	return a.repo.GetPostForWorker(ctx, postID)
}

func (a *postRepoAdapter) UpdatePostStatus(ctx context.Context, postID string, status string) error {
	return a.repo.UpdatePostStatus(ctx, postID, posts.PostStatus(status))
}

func (a *postRepoAdapter) SavePublishResult(ctx context.Context, postID string, result handlers.PublishResult) error {
	return a.repo.SavePublishResult(ctx, postID, result)
}

func (a *postRepoAdapter) GetPublishResults(ctx context.Context, postID string) ([]handlers.PublishResult, error) {
	return a.repo.GetPublishResults(ctx, postID)
}

// ── connectionRepository ──────────────────────────────────────────────────────
// Replaces stubConnectionRepository. Backed by the social_connections table
// via auth.Service — the same service the HTTP server uses.
//
// GetConnection is called by the publish handler once per platform per post.
// It returns:
//   - accessToken:      the decrypted OAuth token (crypto.Decrypt is called
//     inside auth.Service.GetSocialToken)
//   - platformUserID:   the user's ID on that platform, e.g. LinkedIn member ID
//     needed to build "urn:li:person:{id}" in the publisher
type connectionRepository struct {
	authService *auth.Service
}

func (c *connectionRepository) GetConnection(ctx context.Context, userID, platform string) (string, string, error) {
	p := providers.Platform(platform)

	// GetSocialToken:
	//   1. Fetches the social_connections row for userID + platform
	//   2. Returns error if the token is expired ("please reconnect")
	//   3. Decrypts and returns the raw access token
	accessToken, err := c.authService.GetSocialToken(ctx, userID, p)
	if err != nil {
		return "", "", fmt.Errorf("worker: get access token for %s (user %s): %w", platform, userID, err)
	}

	// GetSocialProfile returns the full social_connections row.
	// We only need PlatformUserID here — the LinkedIn publisher uses it to
	// build the member URN: "urn:li:person:{platformUserID}"
	account, err := c.authService.GetSocialProfile(ctx, userID, p)
	if err != nil {
		return "", "", fmt.Errorf("worker: get platform user ID for %s (user %s): %w", platform, userID, err)
	}

	return accessToken, account.PlatformUserID, nil
}

// ── main ──────────────────────────────────────────────────────────────────────
func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, relying on environment variables")
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	// ── Infrastructure ───────────────────────────────────────────────────────
	db, err := database.New()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	redisClient, err := cache.NewRedisClient()
	if err != nil {
		log.Fatal(err)
	}

	redisOpt := redisOptFromEnv()

	// ── Auth service (needed for OAuth token lookup) ──────────────────────────
	// Constructed identically to cmd/api/main.go so both processes share the
	// same logic for token decryption and expiry checking.
	authRepo := auth.NewRepository(db)
	authService := auth.NewService(authRepo, redisClient)

	// ── Posts repo + adapter ─────────────────────────────────────────────────
	postsRepo := posts.NewRepository(db)

	// ── Publish handler ──────────────────────────────────────────────────────
	publishHandler := handlers.NewPublishHandler(
		&postRepoAdapter{repo: postsRepo},
		&connectionRepository{authService: authService},
		[]handlers.SocialPublisher{
			handlers.NewLinkedInPublisher(),
			// handlers.NewInstagramPublisher(),
			// handlers.NewXPublisher(),
		},
		logger,
	)

	// ── Worker (Asynq consumer) ──────────────────────────────────────────────
	worker := scheduler.NewWorker(redisOpt, logger)
	worker.Register(scheduler.TypePublishPost, publishHandler)

	go func() {
		if err := worker.Start(); err != nil {
			log.Fatal(err)
		}
	}()
	log.Println("📨 worker started, waiting for tasks...")

	// ── Graceful shutdown ────────────────────────────────────────────────────
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit

	log.Println("shutting down worker...")
	worker.Shutdown()
}

// redisOptFromEnv mirrors the helper in cmd/api/main.go.
// Both binaries must connect to the same Redis instance.
func redisOptFromEnv() asynq.RedisConnOpt {
	if os.Getenv("APP_ENV") == "production" && os.Getenv("REDIS_URL") != "" {
		opt, err := asynq.ParseRedisURI(os.Getenv("REDIS_URL"))
		if err == nil {
			return opt
		}
	}
	host := os.Getenv("REDIS_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("REDIS_PORT")
	if port == "" {
		port = "6379"
	}
	return asynq.RedisClientOpt{
		Addr:     host + ":" + port,
		Password: os.Getenv("REDIS_PASSWORD"),
	}
}
