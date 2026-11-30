Are.na Royale
=============

*️⃣ A tool to periodically back up the full contents of Are.na blocks and channels in Cloudflare R2.

Settings
--------

Create a `.env` file in the same directory as `docker-compose.yml` and add the following settings (all required).

```
ARENA_API_TOKEN=abc123
ARENA_USER_ID=12345

NEO4J_AUTH=neo4j/pass
NEO4J_USER=neo4j
NEO4J_PASSWORD=pass

R2_S3_API=https://account-id.eu.r2.cloudflarestorage.com
R2_KEY_ID=access-key-id
R2_SECRET=secret-access-key
R2_ARCHIVE_BUCKET=bucket
R2_ARCHIVE_PREFIX=archivefolder

CRON_ENABLED=TRUE

BASIC_AUTH_USERNAME=user
BASIC_AUTH_PASSWORD=pass
```

- `ARENA_API_TOKEN`: to obtain an API token, register an app on https://dev.are.na/.

- `ARENA_USER_ID` is the user to backup. To find out the user ID with a known user slug:
    ```
    curl -X GET https://api.are.na/v2/users/<your-slug-here>
    ```

- `BACKUP_TEST_MODE`: defaults to `true`. Only channel titles starting with `Test` are backed up. Set to `false` for all user-created channels.

- `SQLITE_PATH`: Go database path, defaults to `db.sqlite`.

- Neo4j login/password: free to choose (legacy Flask app).

- Create an R2 bucket and S3 credentials with object read/write access.

Install and run
---------------

With Docker installed, execute:

```bash
$ docker-compose up -d
```

This will:
- start a Neo4j database and create 2 folders for Neo4j data & logs
- run the app on `localhost:5036`
- setup cron to call the `/backup` endpoint everyday at 4:45am UTC

When adding new packages to `requirements.txt`:

```bash
$ docker-compose up --build -d
```

Usage
-----

### Endpoints:

Back up user-created channels and their newly connected blocks (basic auth required).
The Go endpoint uses API v3; media downloading is not implemented yet:
```
curl -X POST localhost:5036/backup
```

Delete the entire database, then back up everything (legacy Flask app only):
```
curl -X POST localhost:5036/backup/reset
```

### Views:

All backed up blocks and channels:
- `localhost:5036/blocks`
- `localhost:5036/blocks/<page number>` with pagination
- `localhost:5036/blocks?nsfw=1` includes blocks from channels with "private" status

All backed up blocks and channels for **\<channel id\>**:
- `localhost:5036/blocks/c/<channel id>`
