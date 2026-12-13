-- Keep the same table and additive migrations as backend/db.js. Older
-- rows retain null for values that were unavailable when they were played.
CREATE TABLE IF NOT EXISTS game_history (
    id BIGSERIAL PRIMARY KEY,
    player_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    played_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    opponent_type TEXT NOT NULL,
    identity_guess TEXT,
    correct_identity BOOLEAN NOT NULL,
    read_earned NUMERIC NOT NULL,
    read_possible NUMERIC NOT NULL,
    round_type TEXT NOT NULL,
    round_earned NUMERIC NOT NULL,
    round_possible NUMERIC NOT NULL,
    distance_km INTEGER,
    model_family TEXT,
    actual_region TEXT,
    actual_country TEXT,
    UNIQUE (player_id, session_id)
);
ALTER TABLE game_history
    ADD COLUMN IF NOT EXISTS transcript JSONB,
    ADD COLUMN IF NOT EXISTS message_count INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS model_family_guess TEXT,
    ADD COLUMN IF NOT EXISTS opponent_identity_guess TEXT,
    ADD COLUMN IF NOT EXISTS opponent_correct_identity BOOLEAN,
    ADD COLUMN IF NOT EXISTS opponent_distance_km INTEGER,
    ADD COLUMN IF NOT EXISTS opponent_model_family_guess TEXT,
    ADD COLUMN IF NOT EXISTS opponent_explanation TEXT,
    ADD COLUMN IF NOT EXISTS guess_location_lat DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS guess_location_lng DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS guess_place JSONB,
    ADD COLUMN IF NOT EXISTS opponent_guess_location_lat DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS opponent_guess_location_lng DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS opponent_guess_place JSONB,
    ADD COLUMN IF NOT EXISTS actual_location_lat DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS actual_location_lng DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS opponent_actual_location_lat DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS opponent_actual_location_lng DOUBLE PRECISION;
CREATE INDEX IF NOT EXISTS idx_game_history_player ON game_history (player_id, played_at DESC);
CREATE INDEX IF NOT EXISTS idx_game_history_played_at ON game_history (played_at DESC);
