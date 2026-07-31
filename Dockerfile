# Stage 1: Build the Go application
FROM golang:1.25-alpine AS builder

# Set the working directory inside the container
WORKDIR /app

# Copy the Go module files and download dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the application source code
COPY . .

# Build both the API and the Worker
RUN CGO_ENABLED=0 GOOS=linux go build -o /api ./cmd/api
RUN CGO_ENABLED=0 GOOS=linux go build -o /worker ./cmd/worker

# Stage 2: Create the minimal production image
FROM alpine:latest
RUN apk --no-cache add ca-certificates

WORKDIR /app

# Copy the compiled binaries and migrations from the builder stage
COPY --from=builder /api /app/api
COPY --from=builder /worker /app/worker
COPY --from=builder /app/migrations /app/migrations

# Expose the port for the API
EXPOSE 8080

# Start both the worker (in the background) and the API (in the foreground)
CMD ["/bin/sh", "-c", "/app/worker & exec /app/api"]
