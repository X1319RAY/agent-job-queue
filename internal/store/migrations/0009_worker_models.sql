-- Model lists each worker reported at startup (candidates for the GUI only).
CREATE TABLE IF NOT EXISTS worker_models (
    worker TEXT NOT NULL,
    agent TEXT NOT NULL,
    source TEXT NOT NULL,
    models_json TEXT NOT NULL,
    error TEXT,
    fetched_at INTEGER,
    reported_at INTEGER NOT NULL,
    PRIMARY KEY (worker, agent)
);

-- Per-worker tier table. A missing entry falls back to model_tiers (the
-- global default), and then to the CLI's own default.
CREATE TABLE IF NOT EXISTS worker_model_tiers (
    worker TEXT NOT NULL,
    agent TEXT NOT NULL,
    tier TEXT NOT NULL,
    model TEXT NOT NULL,
    PRIMARY KEY (worker, agent, tier)
);
