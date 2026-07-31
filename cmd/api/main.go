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
	"github.com/joho/godotenv"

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

	// asynq only takes a single host:port string, not separate vars, so we
	// build it from the same REDIS_HOST / REDIS_PORT your cache client uses.
	redisAddr := redisAddrFromEnv()

	// schedulerClient is the PRODUCER side of Asynq. The API process only
	// ever writes tasks into Redis here — it never executes them. Execution
	// happens in a separate process (cmd/worker), see below.
	schedulerClient := scheduler.NewClient(redisAddr)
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

	r := chi.NewRouter()
	r.Use(middleware.CORS)
	r.Use(chimiddleware.Logger)
	r.Use(chimiddleware.Recoverer)

	r.Mount("/api/auth", authHandler.Router(authMiddleware))
	r.Mount("/api/upload", uploadHandler.Router(authMiddleware))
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

// redisAddrFromEnv builds a host:port string for asynq from REDIS_HOST /
// REDIS_PORT. asynq.RedisClientOpt also has a Password field, but
// scheduler.NewClient / scheduler.NewWorker don't currently accept one —
// fine while REDIS_PASSWORD is empty, but worth extending those
// constructors before you set a real password in any non-local environment.
func redisAddrFromEnv() string {
	host := os.Getenv("REDIS_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("REDIS_PORT")
	if port == "" {
		port = "6379"
	}
	return host + ":" + port
}
