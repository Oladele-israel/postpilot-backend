// pkg/logger/logger.go
package logger

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type contextKey string

const (
	requestIDKey contextKey = "request_id"
	userIDKey    contextKey = "user_id"
	traceIDKey   contextKey = "trace_id"
)

var (
	defaultLogger *slog.Logger
	once          sync.Once
)

// Sensitive keys that must be automatically redacted in production logs
var sensitiveKeys = map[string]bool{
	"password":      true,
	"pass":          true,
	"token":         true,
	"access_token":  true,
	"refresh_token": true,
	"authorization": true,
	"secret":        true,
	"client_secret": true,
	"api_key":       true,
	"apikey":        true,
}

// contextHandler intercepts slog.Record processing to automatically extract
// request_id, user_id, and trace_id from context.Context on every log line.
type contextHandler struct {
	slog.Handler
}

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx != nil {
		if reqID, ok := ctx.Value(requestIDKey).(string); ok && reqID != "" {
			r.AddAttrs(slog.String("request_id", reqID))
		}
		if usrID, ok := ctx.Value(userIDKey).(string); ok && usrID != "" {
			r.AddAttrs(slog.String("user_id", usrID))
		}
		if trcID, ok := ctx.Value(traceIDKey).(string); ok && trcID != "" {
			r.AddAttrs(slog.String("trace_id", trcID))
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithGroup(name)}
}

// Init initializes the production-grade structured logger.
// Environment variables:
//   - APP_ENV: "production" | "staging" | "development"
//   - LOG_LEVEL: "debug" | "info" | "warn" | "error"
//   - LOG_FORMAT: "json" | "text"
//   - LOG_FILE: optional path to write logs to disk (e.g. "logs/app.log")
func Init() *slog.Logger {
	once.Do(func() {
		env := os.Getenv("APP_ENV")
		format := strings.ToLower(os.Getenv("LOG_FORMAT"))
		logFile := os.Getenv("LOG_FILE")

		// Determine Log Level
		level := slog.LevelInfo
		switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
		case "debug":
			level = slog.LevelDebug
		case "warn":
			level = slog.LevelWarn
		case "error":
			level = slog.LevelError
		default:
			if env == "development" {
				level = slog.LevelDebug
			}
		}

		isColoredText := format != "json" && env != "production" && env != "staging"

		// Configure ReplaceAttr for sensitive data redaction, clean source paths, and ANSI level colors
		opts := &slog.HandlerOptions{
			Level:     level,
			AddSource: true,
			ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
				// Automatic sensitive data masking
				keyLower := strings.ToLower(a.Key)
				if sensitiveKeys[keyLower] {
					return slog.String(a.Key, "***REDACTED***")
				}

				// Level Colorization for Terminal Text Logging
				if a.Key == slog.LevelKey && isColoredText {
					level, ok := a.Value.Any().(slog.Level)
					if ok {
						var colorCode string
						switch level {
						case slog.LevelDebug:
							colorCode = "\033[35mDEBUG\033[0m" // Magenta/Purple
						case slog.LevelInfo:
							colorCode = "\033[36mINFO\033[0m"  // Cyan
						case slog.LevelWarn:
							colorCode = "\033[33mWARN\033[0m"  // Yellow
						case slog.LevelError:
							colorCode = "\033[1;31mERROR\033[0m" // Bold Red
						default:
							colorCode = level.String()
						}
						return slog.String(a.Key, colorCode)
					}
				}

				// Trim long file paths in source attribute
				if a.Key == slog.SourceKey {
					if source, ok := a.Value.Any().(*slog.Source); ok {
						source.File = filepath.Base(source.File)
					}
				}
				return a
			},
		}

		// Setup Output Writer (Stdout + optional File)
		var writer io.Writer = os.Stdout
		if logFile != "" {
			if err := os.MkdirAll(filepath.Dir(logFile), 0755); err == nil {
				f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
				if err == nil {
					writer = io.MultiWriter(os.Stdout, f)
				}
			}
		}

		// Choose Handler Format (JSON in Production/Staging, Text in Dev)
		var baseHandler slog.Handler
		if format == "json" || env == "production" || env == "staging" {
			baseHandler = slog.NewJSONHandler(writer, opts)
		} else {
			baseHandler = slog.NewTextHandler(writer, opts)
		}

		// Wrap with Context Handler for automatic RequestID & UserID propagation
		handler := &contextHandler{Handler: baseHandler}

		defaultLogger = slog.New(handler)
		slog.SetDefault(defaultLogger)
	})
	return defaultLogger
}

// Get returns the global slog.Logger instance.
func Get() *slog.Logger {
	if defaultLogger == nil {
		return Init()
	}
	return defaultLogger
}

// Context utilities for injecting tracing metadata into context.Context
func ContextWithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDKey, requestID)
}

func ContextWithUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userIDKey, userID)
}

func ContextWithTraceID(ctx context.Context, traceID string) context.Context {
	return context.WithValue(ctx, traceIDKey, traceID)
}

// Context-aware Logging API
func InfoContext(ctx context.Context, msg string, args ...any) {
	Get().InfoContext(ctx, msg, args...)
}

func ErrorContext(ctx context.Context, msg string, args ...any) {
	Get().ErrorContext(ctx, msg, args...)
}

func WarnContext(ctx context.Context, msg string, args ...any) {
	Get().WarnContext(ctx, msg, args...)
}

func DebugContext(ctx context.Context, msg string, args ...any) {
	Get().DebugContext(ctx, msg, args...)
}

// Standard Package Level Logging API
func Info(msg string, args ...any) {
	Get().Info(msg, args...)
}

func Error(msg string, args ...any) {
	Get().Error(msg, args...)
}

func Warn(msg string, args ...any) {
	Get().Warn(msg, args...)
}

func Debug(msg string, args ...any) {
	Get().Debug(msg, args...)
}

func With(args ...any) *slog.Logger {
	return Get().With(args...)
}
