// cmd/api/main.go
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/hibiken/asynq"
	"github.com/joho/godotenv"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/ai"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/auth"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/middleware"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/posts"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/upload"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/cache"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/database"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, relying on environment variables")
	}

	// ── Infrastructure ──────────────────────────────────────────
	db, err := database.New()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	redisClient, err := cache.NewRedisClient()
	if err != nil {
		log.Fatal(err)
	}
	// NOTE: *cache.RedisClient doesn't currently expose a Close() method.
	// If pkg/cache later adds one (or has an exported underlying *redis.Client
	// field), wire a `defer` for it here so the connection pool drains cleanly
	// on shutdown.

	// asynq setup
	redisOpt := redisOptFromEnv()

	// schedulerClient is the PRODUCER side of Asynq. The API process only
	// ever writes tasks into Redis here — it never executes them. Execution
	// happens in a separate process (cmd/worker), see below.
	schedulerClient := scheduler.NewClient(redisOpt)
	defer schedulerClient.Close()

	// Auth middleware — built once, passed to any router that needs it
	authMiddleware := middleware.RequireAuth(redisClient)

	// Wire up auth
	authRepo := auth.NewRepository(db)
	authService := auth.NewService(authRepo, redisClient)
	authHandler := auth.NewHandler(authService)

	// Wire up posts — the service needs the scheduler client so CreatePost /
	// PublishNow can actually enqueue background work.
	postsRepo := posts.NewRepository(db)
	postsService := posts.NewService(postsRepo, schedulerClient)
	postsHandler := posts.NewHandler(postsService)

	cloudinaryURL := os.Getenv("CLOUDINARY_URL")
	uploadService, err := upload.NewService(cloudinaryURL)
	if err != nil {
		log.Println("WARNING: Failed to initialize cloudinary:", err)
	}
	uploadHandler := upload.NewHandler(uploadService)

	// Wire up AI writer
	aiRepo := ai.NewRepository(db)
	aiService := ai.NewService(aiRepo)
	aiHandler := ai.NewHandler(aiService)

	r := chi.NewRouter()
	r.Use(middleware.CORS)
	r.Use(chimiddleware.Logger)
	r.Use(chimiddleware.Recoverer)

	r.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("pong"))
	})

	r.Mount("/api/auth", authHandler.Router(authMiddleware))
	r.Mount("/api/upload", uploadHandler.Router(authMiddleware))
	r.Mount("/api/ai", aiHandler.Router(authMiddleware))
	r.Mount("/api", postsHandler.Router(authMiddleware))

	port := os.Getenv("PORT")
	if port == "" {
		port = os.Getenv("APP_PORT")
	}
	if port == "" {
		port = "8080"
	}

	srv := &http.Server{Addr: ":" + port, Handler: r}

	go func() {
		log.Printf("🚀 Server running on http://localhost:%s", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit

	log.Println("shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
}

// redisOptFromEnv builds connection options for asynq.
// It uses REDIS_URL in production, otherwise falls back to local vars.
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
