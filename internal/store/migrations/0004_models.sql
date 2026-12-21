ALTER TABLE jobs ADD COLUMN tier TEXT CHECK (tier IN ('light','standard','deep'));
ALTER TABLE jobs ADD COLUMN model TEXT;
ALTER TABLE jobs ADD COLUMN resolved_model TEXT;

CREATE TABLE model_tiers (
    agent TEXT NOT NULL,
    tier TEXT NOT NULL,
    model TEXT NOT NULL,
    PRIMARY KEY (agent, tier)
);
