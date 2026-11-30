PRAGMA foreign_keys = ON;

BEGIN;

CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    -- Preserve flattened legacy properties; API-only users have no Neo4j data.
    neo4j_data JSON CHECK (neo4j_data IS NULL OR json_valid(neo4j_data)),
    -- Latest embedded User object observed during backup.
    api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data))
);

CREATE TABLE blocks (
    id INTEGER PRIMARY KEY,
    type TEXT,
    -- Preserve flattened legacy properties; API-only content has no Neo4j data.
    neo4j_data JSON CHECK (neo4j_data IS NULL OR json_valid(neo4j_data)),
    created_at DATETIME,
    updated_at DATETIME,
    -- Source content without the channel-specific connection object.
    api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data)),
    -- Backup trigger time. For channels, advances only after their contents scan succeeds.
    last_backup_at DATETIME,
    media_data JSON CHECK (media_data IS NULL OR json_valid(media_data)),
    media_error JSON CHECK (media_error IS NULL OR json_valid(media_error)),
    ytdlp_data JSON CHECK (ytdlp_data IS NULL OR json_valid(ytdlp_data)),
    ytdlp_error JSON CHECK (ytdlp_error IS NULL OR json_valid(ytdlp_error)),
    ffmpeg_data JSON CHECK (ffmpeg_data IS NULL OR json_valid(ffmpeg_data)),
    ffmpeg_error JSON CHECK (ffmpeg_error IS NULL OR json_valid(ffmpeg_error))
);

-- User-created channels. Legacy memberships came from Neo4j OWNS relationships.
-- The application checks channel_id refers to blocks.type = 'Channel'.
CREATE TABLE user_channels (
    user_id INTEGER NOT NULL REFERENCES users(id),
    channel_id INTEGER NOT NULL REFERENCES blocks(id),
    PRIMARY KEY (user_id, channel_id)
);

CREATE TABLE connections (
    -- Local identity remains separate from the API identity to preserve migrated rows.
    id INTEGER PRIMARY KEY,
    arena_connection_id INTEGER UNIQUE,
    channel_id INTEGER NOT NULL REFERENCES blocks(id),
    child_id INTEGER NOT NULL REFERENCES blocks(id),
    -- Legacy values are approximate until replaced by connection.connected_at from v3.
    connected_at DATETIME,
    api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data))
);

-- Endpoint pairs are deliberately not unique: each edge has its own identity.
CREATE INDEX connections_channel_id_idx ON connections(channel_id);
CREATE INDEX connections_child_id_idx ON connections(child_id);

COMMIT;
