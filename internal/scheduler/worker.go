// internal/scheduler/worker.go
package scheduler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/hibiken/asynq"
)

// ─────────────────────────────────────────────────────────────────────────────
// WORKER (consumer side)
// ─────────────────────────────────────────────────────────────────────────────
// Worker wraps asynq.Server. It:
//   1. Connects to the same Redis instance as Client
//   2. Spawns a pool of goroutines (Concurrency) that block on Redis queues
//   3. Routes each task type to its registered Handler
//   4. Handles retries, backoff, and dead-letter automatically
//
// Lifecycle (called from main):
//   worker := scheduler.NewWorker(redisAddr, logger)
//   worker.Register(scheduler.TypePublishPost, publishHandler)
//   go worker.Start()          // blocks; run in goroutine
//   // ... on shutdown signal:
//   worker.Shutdown()          // drains in-flight tasks gracefully
// ─────────────────────────────────────────────────────────────────────────────

// Handler is the interface every task handler must satisfy.
// The concrete implementations live in internal/scheduler/handlers/.
type Handler interface {
	Handle(ctx context.Context, t *asynq.Task) error
}

// Worker wraps the Asynq server.
type Worker struct {
	server *asynq.Server
	mux    *asynq.ServeMux
	logger *slog.Logger
}

// NewWorker builds the Asynq server with production-ready config.
func NewWorker(redisAddr string, logger *slog.Logger) *Worker {
	srv := asynq.NewServer(
		asynq.RedisClientOpt{Addr: redisAddr},
		asynq.Config{
			// Concurrency: how many tasks run in parallel.
			// Publishing tasks are I/O-bound (waiting on LinkedIn API),
			// so we can run many concurrently without CPU pressure.
			Concurrency: 20,

			// Queue weights determine priority when the worker is busy.
			// "critical" tasks (publish-now) are processed 3× more often
			// than "default" (scheduled) tasks under load.
			Queues: map[string]int{
				"critical": 6,
				"default":  3,
				"low":      1,
			},

			// StrictPriority: drain higher-priority queues completely
			// before touching lower ones. Set false to use weighted round-robin.
			StrictPriority: false,

			// ErrorHandler is called after every failed task attempt.
			// Use this for alerting (Sentry, PagerDuty, etc.).
			ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, task *asynq.Task, err error) {
				logger.Error("task handler failed",
					"type", task.Type(),
					"payload", string(task.Payload()),
					"err", err,
				)
			}),

			// Logger wires Asynq's internal logs to our structured logger.
			Logger: newAsynqLogger(logger),
		},
	)

	return &Worker{
		server: srv,
		mux:    asynq.NewServeMux(),
		logger: logger,
	}
}

// Register wires a task type to its handler.
// Must be called before Start().
func (w *Worker) Register(taskType string, h Handler) {
	w.mux.HandleFunc(taskType, h.Handle)
	w.logger.Info("registered task handler", "type", taskType)
}

// Start begins processing tasks from Redis. It blocks until Shutdown is called
// or a fatal error occurs. Run this in a goroutine from main().
func (w *Worker) Start() error {
	w.logger.Info("asynq worker starting")
	if err := w.server.Run(w.mux); err != nil {
		return fmt.Errorf("asynq worker: %w", err)
	}
	return nil
}

// Shutdown gracefully drains all in-flight tasks before stopping.
// In-flight tasks are allowed to finish; new tasks are not picked up.
func (w *Worker) Shutdown() {
	w.logger.Info("asynq worker shutting down gracefully")
	w.server.Shutdown()
}

// ─────────────────────────────────────────────────────────────────────────────
// asynqLogger bridges asynq's Logger interface to slog
// ─────────────────────────────────────────────────────────────────────────────

type asynqLogger struct{ l *slog.Logger }

func newAsynqLogger(l *slog.Logger) *asynqLogger { return &asynqLogger{l: l} }

func (a *asynqLogger) Debug(args ...interface{}) {
	a.l.Debug(fmt.Sprint(args...))
}
func (a *asynqLogger) Info(args ...interface{}) {
	a.l.Info(fmt.Sprint(args...))
}
func (a *asynqLogger) Warn(args ...interface{}) {
	a.l.Warn(fmt.Sprint(args...))
}
func (a *asynqLogger) Error(args ...interface{}) {
	a.l.Error(fmt.Sprint(args...))
}
func (a *asynqLogger) Fatal(args ...interface{}) {
	a.l.Error("FATAL: " + fmt.Sprint(args...))
}
