package main

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var backupMutex sync.Mutex
var arenaHTTPClient = &http.Client{Timeout: 60 * time.Second}

// represents both blocks and channels
type ArenaBlock struct {
	ID         int64  `json:"id"`
	Type       string `json:"type"`
	BaseType   string `json:"base_type"`
	Title      string `json:"title"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	Connection *struct {
		ID          int64  `json:"id"`
		ConnectedAt string `json:"connected_at"`
	} `json:"connection"`
}

type ArenaContentsPage struct {
	Blocks     []jsontext.Value `json:"data"`
	Pagination struct {
		CurrentPage  int  `json:"current_page"`
		NextPage     *int `json:"next_page"`
		HasMorePages bool `json:"has_more_pages"`
	} `json:"meta"`
}

func backupUser(w http.ResponseWriter, r *http.Request) {
	// Load backup scope and API credentials
	testChannelsOnly := true
	if testModeVar := os.Getenv("BACKUP_TEST_MODE"); testModeVar != "" {
		var err error
		testChannelsOnly, err = strconv.ParseBool(testModeVar)
		if err != nil {
			serverError(w, errors.New("BACKUP_TEST_MODE must be a boolean"))
			return
		}
	}
	apiToken := os.Getenv("ARENA_API_TOKEN")
	if apiToken == "" {
		serverError(w, errors.New("ARENA_API_TOKEN must be set for backup"))
		return
	}

	// Reject overlapping backups
	if !backupMutex.TryLock() {
		http.Error(w, "Backup already running", http.StatusConflict)
		return
	}
	defer backupMutex.Unlock()

	backupStartedAt := time.Now().UTC().Truncate(time.Second) // Include equal-second connections on the next scan
	backedUpChannelCount := 0
	log.Printf("Starting backup for user %d (test mode: %t)", arenaUserID, testChannelsOnly)

	// Fetch the user's channels
	for pageNumber := 1; ; {
		requestURL := fmt.Sprintf("https://api.are.na/v3/users/%d/contents?type=Channel&per=50&page=%d", arenaUserID, pageNumber)
		channelsPage, err := fetchArenaContentsPage(r.Context(), apiToken, requestURL, pageNumber)
		if err != nil {
			serverError(w, err)
			return
		}
		for _, channelJSON := range channelsPage.Blocks {
			// Select channels within the backup scope
			var channel ArenaBlock
			if err := json.Unmarshal(channelJSON, &channel); err != nil {
				serverError(w, err)
				return
			}
			if channel.ID < 1 || channel.Type != "Channel" {
				serverError(w, errors.New("user contents returned an invalid channel"))
				return
			}
			if testChannelsOnly && !strings.HasPrefix(channel.Title, "Test") {
				continue
			}
			channelUpdatedAt, err := time.Parse(time.RFC3339Nano, channel.UpdatedAt)
			if err != nil {
				serverError(w, fmt.Errorf("channel %d updated_at: %w", channel.ID, err))
				return
			}

			// Determine whether the channel needs a backup
			var storedLastBackupAt sql.NullString
			err = db.QueryRowContext(r.Context(), `select last_backup_at from blocks where id = ?`, channel.ID).Scan(&storedLastBackupAt)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				serverError(w, err)
				return
			}
			var previousBackupAt time.Time
			if storedLastBackupAt.Valid {
				previousBackupAt, err = time.Parse(time.RFC3339Nano, storedLastBackupAt.String)
				if err != nil {
					serverError(w, fmt.Errorf("channel %d last_backup_at: %w", channel.ID, err))
					return
				}
			}
			channelNeedsBackup := previousBackupAt.IsZero() || channelUpdatedAt.After(previousBackupAt)

			// Upsert the channel and its user_channels membership
			tx, err := db.BeginTx(r.Context(), nil)
			if err != nil {
				serverError(w, err)
				return
			}
			if channelNeedsBackup {
				err = processBlock(r.Context(), tx, channelJSON, 0, backupStartedAt)
			}
			if err == nil {
				_, err = tx.ExecContext(r.Context(), `insert into users (id) values (?) on conflict(id) do nothing`, arenaUserID)
			}
			if err == nil {
				_, err = tx.ExecContext(r.Context(), `
					insert into user_channels (user_id, channel_id) values (?, ?)
					on conflict(user_id, channel_id) do nothing
				`, arenaUserID, channel.ID)
			}
			if err != nil {
				_ = tx.Rollback()
				serverError(w, err)
				return
			}
			if err := tx.Commit(); err != nil {
				serverError(w, err)
				return
			}
			if !channelNeedsBackup {
				continue
			}

			// Back up the channel's newly connected blocks
			if err := backupChannelContents(r.Context(), apiToken, channel.ID, previousBackupAt, backupStartedAt); err != nil {
				serverError(w, err)
				return
			}
			backedUpChannelCount++
		}
		if !channelsPage.Pagination.HasMorePages {
			break
		}
		pageNumber = *channelsPage.Pagination.NextPage
	}

	// Return the backup summary
	log.Printf("Backup finished: %d channels", backedUpChannelCount)
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Channels int  `json:"channels"`
		TestMode bool `json:"test_mode"`
	}{backedUpChannelCount, testChannelsOnly})
}

func backupChannelContents(ctx context.Context, apiToken string, channelID int64, previousBackupAt, backupStartedAt time.Time) error {
	log.Printf("Backing up channel %d", channelID)
	for pageNumber := 1; ; {
		// Fetch channel contents, newest connections first
		requestURL := fmt.Sprintf("https://api.are.na/v3/channels/%d/contents?per=50&sort=created_at_desc&page=%d", channelID, pageNumber)
		contentsPage, err := fetchArenaContentsPage(ctx, apiToken, requestURL, pageNumber)
		if err != nil {
			return err
		}

		// Merge this page's blocks and connections until the previous backup
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		reachedPreviousBackup := false
		for _, blockJSON := range contentsPage.Blocks {
			var block ArenaBlock
			if err = json.Unmarshal(blockJSON, &block); err != nil {
				break
			}
			if block.Connection == nil || block.Connection.ID < 1 {
				err = fmt.Errorf("channel %d block is missing its connection", channelID)
				break
			}
			var connectedAt time.Time
			connectedAt, err = time.Parse(time.RFC3339Nano, block.Connection.ConnectedAt)
			if err != nil {
				break
			}
			if !previousBackupAt.IsZero() && connectedAt.Before(previousBackupAt) {
				reachedPreviousBackup = true
				break
			}
			if err = processBlock(ctx, tx, blockJSON, channelID, backupStartedAt); err != nil {
				break
			}
		}

		// Save the page before advancing to the next one
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("channel %d page %d: %w", channelID, pageNumber, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if reachedPreviousBackup || !contentsPage.Pagination.HasMorePages {
			break
		}
		pageNumber = *contentsPage.Pagination.NextPage
	}

	// Mark the channel backup complete
	_, err := db.ExecContext(ctx, `update blocks set last_backup_at = ? where id = ? and type = 'Channel'`,
		backupStartedAt.Format(time.RFC3339Nano), channelID)
	return err
}

func processBlock(ctx context.Context, tx *sql.Tx, blockJSON jsontext.Value, parentChannelID int64, backupStartedAt time.Time) error {
	// Decode the block identity and source timestamps
	var block ArenaBlock
	if err := json.Unmarshal(blockJSON, &block); err != nil {
		return err
	}
	if block.ID < 1 || (block.Type != "Channel" && (block.BaseType != "Block" || block.Type == "")) {
		return errors.New("invalid API block identity or type")
	}
	blockCreatedAt, err := time.Parse(time.RFC3339Nano, block.CreatedAt)
	if err != nil {
		return fmt.Errorf("block %d created_at: %w", block.ID, err)
	}
	blockUpdatedAt, err := time.Parse(time.RFC3339Nano, block.UpdatedAt)
	if err != nil {
		return fmt.Errorf("block %d updated_at: %w", block.ID, err)
	}

	// Prepare separate block and connection snapshots
	var blockFields map[string]jsontext.Value
	if err := json.Unmarshal(blockJSON, &blockFields); err != nil {
		return err
	}
	connectionJSON := blockFields["connection"]
	delete(blockFields, "connection")
	blockSnapshotJSON, err := json.Marshal(blockFields)
	if err != nil {
		return err
	}

	// Upsert blocks with the current API snapshot
	var blockLastBackupAt any
	if block.Type != "Channel" { // Channel checkpoints advance only after their contents scan succeeds.
		blockLastBackupAt = backupStartedAt.Format(time.RFC3339Nano)
	}
	_, err = tx.ExecContext(ctx, `
		insert into blocks (id, type, created_at, updated_at, api_v3_data, last_backup_at)
		values (?, ?, ?, ?, ?, ?)
		on conflict(id) do update set type = excluded.type,
			created_at = excluded.created_at, updated_at = excluded.updated_at,
			api_v3_data = excluded.api_v3_data,
			last_backup_at = case when excluded.type = 'Channel' then blocks.last_backup_at else excluded.last_backup_at end
	`, block.ID, block.Type, blockCreatedAt.UTC().Format(time.RFC3339Nano), blockUpdatedAt.UTC().Format(time.RFC3339Nano),
		string(blockSnapshotJSON), blockLastBackupAt)
	if err != nil {
		return err
	}

	// Upsert users with the block author or channel owner snapshot
	userJSON := blockFields["user"]
	if block.Type == "Channel" {
		userJSON = blockFields["owner"]
	}
	if len(userJSON) != 0 && string(userJSON) != "null" {
		var user struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(userJSON, &user); err != nil {
			return err
		}
		if user.Type == "User" && user.ID > 0 {
			_, err = tx.ExecContext(ctx, `
				insert into users (id, api_v3_data) values (?, ?)
				on conflict(id) do update set api_v3_data = excluded.api_v3_data
			`, user.ID, string(userJSON))
			if err != nil {
				return err
			}
		}
	}

	// Upsert the connection to the parent channel
	if parentChannelID == 0 {
		return nil
	}
	if block.Connection == nil || block.Connection.ID < 1 {
		return errors.New("missing API connection")
	}
	connectedAt, err := time.Parse(time.RFC3339Nano, block.Connection.ConnectedAt)
	if err != nil {
		return err
	}

	// Attach the API identity to an existing legacy connection when available
	_, err = tx.ExecContext(ctx, `
		update connections set arena_connection_id = ?, connected_at = ?, api_v3_data = ?
		where id = (
			select id from connections where channel_id = ? and child_id = ? and arena_connection_id is null
			order by id limit 1
		) and not exists (select 1 from connections where arena_connection_id = ?)
	`, block.Connection.ID, connectedAt.UTC().Format(time.RFC3339Nano), string(connectionJSON), parentChannelID, block.ID, block.Connection.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		insert into connections (arena_connection_id, channel_id, child_id, connected_at, api_v3_data)
		values (?, ?, ?, ?, ?)
		on conflict(arena_connection_id) do update set channel_id = excluded.channel_id,
			child_id = excluded.child_id, connected_at = excluded.connected_at, api_v3_data = excluded.api_v3_data
	`, block.Connection.ID, parentChannelID, block.ID, connectedAt.UTC().Format(time.RFC3339Nano), string(connectionJSON))
	return err
}

func fetchArenaContentsPage(ctx context.Context, apiToken, requestURL string, pageNumber int) (ArenaContentsPage, error) {
	var contentsPage ArenaContentsPage
	for attempt := 0; ; attempt++ {
		// Request the contents page with bearer authentication
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
		if err != nil {
			return contentsPage, err
		}
		request.Header.Set("Authorization", "Bearer "+apiToken)
		request.Header.Set("Accept", "application/json")
		request.Header.Set("User-Agent", "hello i love are.na/1.0")
		response, err := arenaHTTPClient.Do(request)
		if err != nil {
			return contentsPage, fmt.Errorf("Are.na request failed: %w", err)
		}

		// Wait for the API rate limit before retrying
		if response.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			retryDelay := time.Minute
			if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds >= 0 {
				retryDelay = time.Duration(seconds) * time.Second
			} else if resetAt, err := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				retryDelay = time.Until(time.Unix(resetAt, 0))
			}
			response.Body.Close()
			if retryDelay < time.Second {
				retryDelay = time.Second
			}
			log.Printf("Are.na rate limited; waiting %s", retryDelay)
			retryTimer := time.NewTimer(retryDelay)
			select {
			case <-ctx.Done():
				retryTimer.Stop()
				return contentsPage, ctx.Err()
			case <-retryTimer.C:
			}
			continue
		}

		// Reject unsuccessful API responses
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			// Do not log response bodies or tokens; API errors may contain private data.
			parsedURL, _ := url.Parse(requestURL)
			return contentsPage, fmt.Errorf("Are.na %s returned HTTP %d", parsedURL.Path, response.StatusCode)
		}

		// Populate contentsPage and validate its pagination
		err = json.UnmarshalRead(response.Body, &contentsPage)
		response.Body.Close()
		if err != nil {
			return contentsPage, fmt.Errorf("decode Are.na response: %w", err)
		}
		if contentsPage.Blocks == nil || contentsPage.Pagination.CurrentPage != pageNumber ||
			(contentsPage.Pagination.HasMorePages && (contentsPage.Pagination.NextPage == nil || *contentsPage.Pagination.NextPage != pageNumber+1)) {
			return contentsPage, errors.New("invalid Are.na pagination response")
		}
		return contentsPage, nil
	}
}
