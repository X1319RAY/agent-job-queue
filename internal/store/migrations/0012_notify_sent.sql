-- Notices already delivered to the webhook, so each is sent once.
CREATE TABLE IF NOT EXISTS notify_sent (
    ref TEXT PRIMARY KEY,
    sent_at INTEGER NOT NULL
);
