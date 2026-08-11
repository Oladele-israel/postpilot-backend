-- AI generation history — stores every prompt + result pair
-- so users can revisit and reuse past generations.
CREATE TABLE ai_generations (
    id          UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    prompt      TEXT NOT NULL,
    platforms   JSONB NOT NULL DEFAULT '[]',
    tone        VARCHAR(50) NOT NULL DEFAULT 'professional',
    options     JSONB NOT NULL DEFAULT '{}',
    results     JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT NOW()
);

-- Users typically view their own history sorted by recency
CREATE INDEX idx_ai_generations_user ON ai_generations(user_id, created_at DESC);
