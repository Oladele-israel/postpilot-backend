// internal/ai/repository.go
package ai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Oladele-israel/socialmedia-post-automation/pkg/database"
)

// Repository handles all DB operations for AI generations.
type Repository struct {
	db *database.DB
}

func NewRepository(db *database.DB) *Repository {
	return &Repository{db: db}
}

// SaveGeneration persists a completed generation so the user can revisit it.
func (r *Repository) SaveGeneration(ctx context.Context, userID string, input GenerateInput, results map[string]PlatformResult) (*Generation, error) {
	platformsJSON, err := json.Marshal(input.Platforms)
	if err != nil {
		return nil, fmt.Errorf("marshal platforms: %w", err)
	}
	optionsJSON, err := json.Marshal(input.Options)
	if err != nil {
		return nil, fmt.Errorf("marshal options: %w", err)
	}
	resultsJSON, err := json.Marshal(results)
	if err != nil {
		return nil, fmt.Errorf("marshal results: %w", err)
	}

	const q = `
		INSERT INTO ai_generations (user_id, prompt, platforms, tone, options, results)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, user_id, prompt, platforms, tone, options, results, created_at`

	var gen Generation
	err = r.db.GetContext(ctx, &gen, q,
		userID, input.Prompt, platformsJSON, input.Tone, optionsJSON, resultsJSON,
	)
	if err != nil {
		return nil, fmt.Errorf("save generation: %w", err)
	}
	return &gen, nil
}

// GetHistory returns the user's recent generations, newest first.
func (r *Repository) GetHistory(ctx context.Context, userID string, limit, offset int) ([]*Generation, error) {
	const q = `
		SELECT id, user_id, prompt, platforms, tone, options, results, created_at
		FROM ai_generations
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3`

	var gens []*Generation
	if err := r.db.SelectContext(ctx, &gens, q, userID, limit, offset); err != nil {
		return nil, fmt.Errorf("get history: %w", err)
	}
	return gens, nil
}

// DeleteGeneration removes a single generation (must belong to the user).
func (r *Repository) DeleteGeneration(ctx context.Context, id, userID string) error {
	const q = `DELETE FROM ai_generations WHERE id = $1 AND user_id = $2`
	res, err := r.db.ExecContext(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("delete generation: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("generation not found")
	}
	return nil
}
