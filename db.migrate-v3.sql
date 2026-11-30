-- Run once against the legacy SQLite schema, with the application stopped.
-- Back up the database first. This migration preserves all legacy records and IDs.
PRAGMA foreign_keys = OFF;

BEGIN IMMEDIATE;

CREATE TABLE users_v3 (
    id INTEGER PRIMARY KEY,
    neo4j_data JSON CHECK (neo4j_data IS NULL OR json_valid(neo4j_data)),
    api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data))
);
INSERT INTO users_v3 (id, neo4j_data) SELECT id, neo4j_data FROM users;
DROP TABLE users;
ALTER TABLE users_v3 RENAME TO users;

CREATE TABLE blocks_v3 (
    id INTEGER PRIMARY KEY,
    type TEXT,
    neo4j_data JSON CHECK (neo4j_data IS NULL OR json_valid(neo4j_data)),
    created_at DATETIME,
    updated_at DATETIME,
    api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data)),
    last_backup_at DATETIME,
    media_data JSON CHECK (media_data IS NULL OR json_valid(media_data)),
    media_error JSON CHECK (media_error IS NULL OR json_valid(media_error)),
    ytdlp_data JSON CHECK (ytdlp_data IS NULL OR json_valid(ytdlp_data)),
    ytdlp_error JSON CHECK (ytdlp_error IS NULL OR json_valid(ytdlp_error)),
    ffmpeg_data JSON CHECK (ffmpeg_data IS NULL OR json_valid(ffmpeg_data)),
    ffmpeg_error JSON CHECK (ffmpeg_error IS NULL OR json_valid(ffmpeg_error))
);
INSERT INTO blocks_v3 (id, type, neo4j_data) SELECT id, type, neo4j_data FROM blocks;
DROP TABLE blocks;
ALTER TABLE blocks_v3 RENAME TO blocks;

ALTER TABLE connections ADD COLUMN arena_connection_id INTEGER;
ALTER TABLE connections ADD COLUMN api_v3_data JSON CHECK (api_v3_data IS NULL OR json_valid(api_v3_data));
CREATE UNIQUE INDEX connections_arena_connection_id_idx ON connections(arena_connection_id);

-- Abort rather than commit if any existing membership is invalid.
CREATE TEMP TABLE migration_foreign_keys_valid (valid INTEGER CHECK (valid = 1));
INSERT INTO migration_foreign_keys_valid SELECT NOT EXISTS (SELECT 1 FROM pragma_foreign_key_check);
DROP TABLE migration_foreign_keys_valid;

COMMIT;
PRAGMA foreign_keys = ON;
