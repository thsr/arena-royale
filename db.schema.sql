-- Current schema snapshot for db.sqlite, not a migration or a data dump.
-- Execute against an empty SQLite database to recreate the schema.
-- JSON and DATETIME are declared types, not enforced storage formats in SQLite.
-- Foreign-key enforcement must be enabled on each application connection.
PRAGMA foreign_keys = ON;

BEGIN;

CREATE TABLE users (
    -- API user ID.
    id INTEGER PRIMARY KEY,
    -- User-prefixed properties copied from the most recently updated source
    -- channel. Original user_* names and values are retained without refactoring.
    neo4j_data JSON NOT NULL CHECK (json_valid(neo4j_data))
);

-- Both Neo4j n:Block and n:Channel share this table, keyed by their API IDs.
-- Current type values include Image, Link, Embed, Attachment, Text, Block,
-- and Channel. The column is nullable and its values are not constrained.
-- class='Media' became type = 'Embed' while migrating to match v3 API, their JSON is unchanged.
CREATE TABLE blocks (
    id INTEGER PRIMARY KEY,
    type TEXT,
    -- Complete properties from the selected Neo4j node, retaining flattened keys.
    -- For channel IDs present under both Neo4j labels, the newer payload won.
    neo4j_data JSON NOT NULL CHECK (json_valid(neo4j_data))
);

-- Memberships migrated only from existing Neo4j OWNS relationships so orphan "Channel" blocks might exist
-- A foreign key enforces existence, not type: the application must also require
-- the referenced channel to have blocks.type = 'Channel'.
CREATE TABLE user_channels (
    user_id INTEGER NOT NULL REFERENCES users(id),
    channel_id INTEGER NOT NULL REFERENCES blocks(id),
    PRIMARY KEY (user_id, channel_id)
);

-- Directed membership: child_id belongs to the parent channel_id.
-- As with user_channels, channel_id must refer to blocks.type = 'Channel'; this rule
-- is not enforced by the schema. child_id may refer to any block type.
CREATE TABLE connections (
    -- Local SQLite-generated identity, NOT an API connection ID.
    -- Omitting id on INSERT assigns a rowid; AUTOINCREMENT is not required.
    id INTEGER PRIMARY KEY,
    channel_id INTEGER NOT NULL REFERENCES blocks(id),
    child_id INTEGER NOT NULL REFERENCES blocks(id),
    -- Migrated values are ISO 8601 UTC strings copied from the child block's
    -- connected_at, not from the relationship. For shared children, the same
    -- approximate timestamp can therefore appear under multiple channels.
    connected_at DATETIME
);

-- Endpoint pairs are deliberately not unique: each edge has its own identity.
CREATE INDEX connections_channel_id_idx ON connections(channel_id);
CREATE INDEX connections_child_id_idx ON connections(child_id);

COMMIT;
