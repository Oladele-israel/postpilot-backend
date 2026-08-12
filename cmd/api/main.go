// @title           PostPilot Social Media Automation API
// @version         1.0.0
// @description     Production-Grade Backend REST API for AI Content Generation, Multi-Platform Asynchronous Publishing, OAuth Connections, and Media Vault.
// @termsOfService  https://postpilot.app/terms

// @contact.name   PostPilot Engineering Team
// @contact.url    https://github.com/Oladele-israel/socialmedia-post-automation
// @contact.email  engineering@postpilot.app

// @host      localhost:8080
// @BasePath  /

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type 'Bearer <your_token>' to authenticate requests.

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
	httpSwagger "github.com/swaggo/http-swagger/v2"

	_ "github.com/Oladele-israel/socialmedia-post-automation/docs"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/ai"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/auth"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/middleware"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/posts"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/scheduler"
	"github.com/Oladele-israel/socialmedia-post-automation/internal/upload"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/cache"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/database"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/logger"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, relying on environment variables")
	}

	// Initialize structured Logger (JSON in production, text in dev)
	appLogger := logger.Init()
	appLogger.Info("Initializing PostPilot Backend Server...")

	// ── Infrastructure ──────────────────────────────────────────
	db, err := database.New()
	if err != nil {
		appLogger.Error("Failed to connect to PostgreSQL database", "error", err)
		log.Fatal(err)
	}
	defer db.Close()

	redisClient, err := cache.NewRedisClient()
	if err != nil {
		appLogger.Error("Failed to connect to Redis cache", "error", err)
		log.Fatal(err)
	}

	// asynq setup
	redisOpt := redisOptFromEnv()

	schedulerClient := scheduler.NewClient(redisOpt)
	defer schedulerClient.Close()

	// Auth middleware
	authMiddleware := middleware.RequireAuth(redisClient)

	// Wire up auth
	authRepo := auth.NewRepository(db)
	authService := auth.NewService(authRepo, redisClient)
	authHandler := auth.NewHandler(authService)

	// Wire up posts
	postsRepo := posts.NewRepository(db)
	postsService := posts.NewService(postsRepo, schedulerClient)
	postsHandler := posts.NewHandler(postsService)

	cloudinaryURL := os.Getenv("CLOUDINARY_URL")
	uploadService, err := upload.NewService(cloudinaryURL)
	if err != nil {
		appLogger.Warn("Failed to initialize Cloudinary service", "error", err)
	}
	uploadHandler := upload.NewHandler(uploadService)

	// Wire up AI writer
	aiRepo := ai.NewRepository(db)
	aiService := ai.NewService(aiRepo)
	aiHandler := ai.NewHandler(aiService)

	// Rate Limiters & Idempotency Middlewares
	generalRateLimiter := middleware.RateLimiter(redisClient, 100, time.Minute)
	aiRateLimiter := middleware.RateLimiter(redisClient, 15, time.Minute)
	idempotencyMiddleware := middleware.Idempotency(redisClient)

	r := chi.NewRouter()
	r.Use(middleware.CORS)
	r.Use(middleware.RequestLogger)
	r.Use(chimiddleware.Recoverer)

	r.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("pong"))
	})

	// Swagger Interactive API Docs Route
	r.Get("/swagger/*", httpSwagger.WrapHandler)

	// API Routes Grouped with Rate Limiting & Idempotency
	r.Group(func(r chi.Router) {
		r.Use(generalRateLimiter)
		r.Use(idempotencyMiddleware)

		r.Mount("/api/auth", authHandler.Router(authMiddleware))
		r.Mount("/api/upload", uploadHandler.Router(authMiddleware))
		r.Mount("/api", postsHandler.Router(authMiddleware))
	})

	r.Group(func(r chi.Router) {
		r.Use(aiRateLimiter)
		r.Use(idempotencyMiddleware)

		r.Mount("/api/ai", aiHandler.Router(authMiddleware))
	})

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
