-- Shadow copies of monolith-owned data. Kept in sync via POST/DELETE
-- /internal/users/sync and /internal/matches/sync (see internal/sync).
CREATE TABLE IF NOT EXISTS users (
    id          BIGINT PRIMARY KEY,
    username    TEXT NOT NULL DEFAULT '',
    full_name   TEXT NOT NULL DEFAULT '',
    photo_url   TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS matches (
    id          BIGINT PRIMARY KEY,
    user1_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user2_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    matched_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Chat-owned data from here down.
CREATE TABLE IF NOT EXISTS conversations (
    id                 BIGSERIAL PRIMARY KEY,
    match_id           BIGINT NOT NULL UNIQUE REFERENCES matches(id) ON DELETE CASCADE,
    public_id          TEXT NOT NULL UNIQUE,
    user1_last_typed   TIMESTAMPTZ,
    user2_last_typed   TIMESTAMPTZ,
    last_message_at    TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS conversations_last_message_idx ON conversations (last_message_at DESC);

CREATE TABLE IF NOT EXISTS conversation_preferences (
    id                  BIGSERIAL PRIMARY KEY,
    user_id             BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id     BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    nickname            TEXT NOT NULL DEFAULT '',
    is_archived         BOOLEAN NOT NULL DEFAULT false,
    is_muted            BOOLEAN NOT NULL DEFAULT false,
    is_pinned           BOOLEAN NOT NULL DEFAULT false,
    notify_screenshots  BOOLEAN NOT NULL DEFAULT true,
    secure_chat         BOOLEAN NOT NULL DEFAULT false,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, conversation_id)
);
CREATE INDEX IF NOT EXISTS convpref_user_archived_idx ON conversation_preferences (user_id, is_archived);

CREATE TABLE IF NOT EXISTS user_blocks (
    id          BIGSERIAL PRIMARY KEY,
    blocker_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    blocked_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (blocker_id, blocked_id)
);

CREATE TABLE IF NOT EXISTS messages (
    id                        BIGSERIAL PRIMARY KEY,
    conversation_id           BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    sender_id                 BIGINT NOT NULL REFERENCES users(id),
    content                   TEXT NOT NULL DEFAULT '',
    image_url                 TEXT NOT NULL DEFAULT '',
    message_type              TEXT NOT NULL DEFAULT 'text',
    event_code                TEXT NOT NULL DEFAULT '',
    reply_to_id               BIGINT REFERENCES messages(id) ON DELETE SET NULL,
    "timestamp"                TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at              TIMESTAMPTZ,
    read_at                   TIMESTAMPTZ,
    edited_at                 TIMESTAMPTZ,
    is_read                   BOOLEAN NOT NULL DEFAULT false,
    is_deleted_for_everyone   BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS msg_convo_ts_idx ON messages (conversation_id, "timestamp" DESC);
CREATE INDEX IF NOT EXISTS msg_convo_read_sender_idx ON messages (conversation_id, is_read, sender_id);

CREATE TABLE IF NOT EXISTS message_deleted_by (
    message_id  BIGINT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (message_id, user_id)
);

CREATE TABLE IF NOT EXISTS message_reactions (
    id          BIGSERIAL PRIMARY KEY,
    message_id  BIGINT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    emoji       TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (message_id, user_id, emoji)
);

CREATE TABLE IF NOT EXISTS user_reports (
    id                BIGSERIAL PRIMARY KEY,
    reporter_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    reported_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id   BIGINT REFERENCES conversations(id) ON DELETE SET NULL,
    reason            TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
