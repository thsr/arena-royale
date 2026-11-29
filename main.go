package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	_ "github.com/mattn/go-sqlite3"
)

// Keep each block's database fields alongside its parent channels for display.
type Block struct {
	ID        int64
	Type      string
	Neo4jData map[string]any
	Channels  []Block
}

// Group the blocks, sidebar channels, and navigation links rendered on one page.
type Page struct {
	Blocks             []Block
	Channels           []Block
	ThisChannel        *Block
	PaginationPrevious string
	PaginationNext     string
}

// Share the database, parsed templates, and expected credentials across requests.
var db *sql.DB
var views *template.Template
var usernameHash [32]byte
var passwordHash [32]byte

func main() {
	// Load .env settings without replacing exported environment variables.
	err := godotenv.Load(".env")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Fatal(err)
		}
	}
	// Reject missing credentials and R2 settings before accepting requests.
	for _, name := range []string{"BASIC_AUTH_USERNAME", "BASIC_AUTH_PASSWORD", "R2_S3_API", "R2_KEY_ID", "R2_SECRET", "R2_ARCHIVE_BUCKET"} {
		if os.Getenv(name) == "" {
			log.Fatalf("%s must be set", name)
		}
	}
	// Hash the configured credentials for constant-time comparisons on each request.
	usernameHash = sha256.Sum256([]byte(os.Getenv("BASIC_AUTH_USERNAME")))
	passwordHash = sha256.Sum256([]byte(os.Getenv("BASIC_AUTH_PASSWORD")))
	// Validate the R2 endpoint and load the settings used to sign archived media links.
	r2Endpoint, err = url.Parse(os.Getenv("R2_S3_API"))
	if err != nil {
		log.Fatal("invalid R2_S3_API: ", err)
	}
	if r2Endpoint.Scheme != "https" && r2Endpoint.Scheme != "http" {
		log.Fatal("R2_S3_API must use http or https")
	}
	if r2Endpoint.Host == "" || r2Endpoint.User != nil || r2Endpoint.RawQuery != "" || r2Endpoint.Fragment != "" {
		log.Fatal("R2_S3_API must be an endpoint URL without credentials, query, or fragment")
	}
	r2KeyID = os.Getenv("R2_KEY_ID")
	r2Secret = os.Getenv("R2_SECRET")
	r2Bucket = os.Getenv("R2_ARCHIVE_BUCKET")
	r2Prefix = strings.Trim(os.Getenv("R2_ARCHIVE_PREFIX"), "/")

	// Open databasePath read-only and disable writes on every SQLite connection.
	databasePath := os.Getenv("SQLITE_PATH")
	if databasePath == "" {
		databasePath = "db.sqlite"
	}
	databasePath, err = filepath.Abs(databasePath)
	if err != nil {
		log.Fatal(err)
	}
	databaseURL := url.URL{Scheme: "file", Path: databasePath}
	databaseURL.RawQuery = "mode=ro&_query_only=on&_foreign_keys=on&_busy_timeout=5000"
	db, err = sql.Open("sqlite3", databaseURL.String())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		log.Fatal(err)
	}

	// Parse the page templates into views and register lowercase and date formatting.
	views, err = template.New("layout.html").Funcs(template.FuncMap{
		"lower": strings.ToLower,
		"date":  datePrefix,
	}).ParseFiles("html/layout.html", "html/block.html")
	if err != nil {
		log.Fatal(err)
	}

	// Register the page, JSON, and static routes behind one Basic Auth check.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /blocks", blocks)
	mux.HandleFunc("GET /blocks/{page}", blocks)
	mux.HandleFunc("GET /jsonblock/{id}", jsonBlock)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static"))))
	server := http.Server{
		Addr:              ":5036",
		Handler:           basicAuth(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Print("Listening on http://localhost:5036")
	log.Fatal(server.ListenAndServe())
}

func blocks(w http.ResponseWriter, r *http.Request) {
	// Calculate offset from pageNumber and per, defaulting invalid per values to 500.
	pageNumber := 1
	if r.PathValue("page") != "" {
		var err error
		pageNumber, err = strconv.Atoi(r.PathValue("page"))
		if err != nil || pageNumber < 1 {
			http.Error(w, "Invalid page", http.StatusBadRequest)
			return
		}
	}
	per := 500
	if r.URL.Query().Get("per") != "" {
		parsed, err := strconv.Atoi(r.URL.Query().Get("per"))
		if err == nil {
			per = parsed
		}
	}
	if per < 1 {
		http.Error(w, "Invalid per", http.StatusBadRequest)
		return
	}
	if pageNumber-1 > int(^uint(0)>>1)/per {
		http.Error(w, "Page is too large", http.StatusBadRequest)
		return
	}
	offset := (pageNumber - 1) * per

	// Build membershipFilter to select one channel, all channels, or non-private channels.
	channelID := int64(0)
	channelArgument := r.URL.Query().Get("channel")
	if channelArgument != "" {
		var err error
		channelID, err = strconv.ParseInt(channelArgument, 10, 64)
		if err != nil || channelID < 1 {
			http.Error(w, "Invalid channel", http.StatusBadRequest)
			return
		}
	}
	membershipFilter := "c.type = 'Channel' AND json_extract(c.neo4j_data, '$.status') <> 'private'"
	var filterArguments []any
	if r.URL.Query().Get("nsfw") != "" {
		membershipFilter = "c.type = 'Channel'"
	}
	if channelID != 0 {
		membershipFilter = "c.type = 'Channel' AND c.id = ?"
		filterArguments = append(filterArguments, channelID)
	}

	// Populate page.ThisChannel with the selected channel, or return 404 if it is missing.
	var page Page
	if channelID != 0 {
		channel := Block{}
		var properties []byte
		err := db.QueryRowContext(r.Context(), `
			SELECT id, type, neo4j_data FROM blocks WHERE id = ? AND type = 'Channel'
		`, channelID).Scan(&channel.ID, &channel.Type, &properties)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(properties, &channel.Neo4jData); err != nil {
			serverError(w, err)
			return
		}
		page.ThisChannel = &channel
	}

	// Populate page.Blocks with one page of distinct blocks matching membershipFilter.
	arguments := append([]any{}, filterArguments...)
	arguments = append(arguments, per, offset)
	rows, err := db.QueryContext(r.Context(), `
		SELECT b.id, b.type, b.neo4j_data
		FROM blocks b
		WHERE EXISTS (
			SELECT 1 FROM connections cn
			JOIN blocks c ON c.id = cn.channel_id
			WHERE cn.child_id = b.id AND `+membershipFilter+`
		)
		ORDER BY json_extract(b.neo4j_data, '$.connected_at') DESC, b.id DESC
		LIMIT ? OFFSET ?
	`, arguments...)
	if err != nil {
		serverError(w, err)
		return
	}
	blockPositions := make(map[int64]int)
	var blockArguments []any
	for rows.Next() {
		var block Block
		var properties []byte
		if err := rows.Scan(&block.ID, &block.Type, &properties); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(properties, &block.Neo4jData); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := downloadProps(block.Neo4jData); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		blockPositions[block.ID] = len(page.Blocks)
		blockArguments = append(blockArguments, block.ID)
		page.Blocks = append(page.Blocks, block)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		serverError(w, err)
		return
	}

	// Populate each page.Blocks entry's Channels with its parents matching membershipFilter.
	if len(page.Blocks) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(page.Blocks)), ",")
		arguments = append(blockArguments, filterArguments...)
		rows, err = db.QueryContext(r.Context(), `
			SELECT DISTINCT cn.child_id, c.id, c.type, c.neo4j_data
			FROM connections cn JOIN blocks c ON c.id = cn.channel_id
			WHERE cn.child_id IN (`+placeholders+`) AND `+membershipFilter+`
			ORDER BY c.id
		`, arguments...)
		if err != nil {
			serverError(w, err)
			return
		}
		for rows.Next() {
			var childID int64
			var channel Block
			var properties []byte
			if err := rows.Scan(&childID, &channel.ID, &channel.Type, &properties); err != nil {
				rows.Close()
				serverError(w, err)
				return
			}
			if err := json.Unmarshal(properties, &channel.Neo4jData); err != nil {
				rows.Close()
				serverError(w, err)
				return
			}
			position := blockPositions[childID]
			page.Blocks[position].Channels = append(page.Blocks[position].Channels, channel)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			serverError(w, err)
			return
		}
	}

	// Populate page.Channels with the configured owner's channels for the sidebar.
	rows, err = db.QueryContext(r.Context(), `
		SELECT id, type, neo4j_data FROM blocks WHERE type = 'Channel' AND json_extract(neo4j_data, '$.owner_id') = 33234
		ORDER BY json_extract(neo4j_data, '$.added_to_at') DESC, id DESC
	`)
	if err != nil {
		serverError(w, err)
		return
	}
	for rows.Next() {
		var channel Block
		var properties []byte
		if err := rows.Scan(&channel.ID, &channel.Type, &properties); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(properties, &channel.Neo4jData); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		page.Channels = append(page.Channels, channel)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		serverError(w, err)
		return
	}

	// Build page navigation links, retaining only channel and offering Next for 500 blocks.
	paginationArgument := ""
	if channelArgument != "" {
		paginationArgument = "?channel=" + url.QueryEscape(channelArgument)
	}
	if pageNumber != 1 {
		page.PaginationPrevious = "/blocks/" + strconv.Itoa(pageNumber-1) + paginationArgument
	}
	if len(page.Blocks) == 500 {
		page.PaginationNext = "/blocks/" + strconv.Itoa(pageNumber+1) + paginationArgument
	}

	// Render page into output before sending HTML so template errors return a clean 500.
	var output bytes.Buffer
	if err := views.ExecuteTemplate(&output, "layout.html", page); err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = output.WriteTo(w)
}

func jsonBlock(w http.ResponseWriter, r *http.Request) {
	// Read properties for the requested block ID, returning 400 for invalid IDs or 404 for missing blocks.
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Invalid block ID", http.StatusBadRequest)
		return
	}
	var properties []byte
	err = db.QueryRowContext(r.Context(), "SELECT neo4j_data FROM blocks WHERE id = ?", id).Scan(&properties)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	// Sign the archived media URLs in data and return the block properties as JSON.
	var data map[string]any
	if err := json.Unmarshal(properties, &data); err != nil {
		serverError(w, err)
		return
	}
	if err := downloadProps(data); err != nil {
		serverError(w, err)
		return
	}
	output, err := json.Marshal(data)
	if err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(output)
}

func basicAuth(next http.Handler) http.Handler {
	// Challenge requests with missing or incorrect credentials before serving any route.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		providedUsername := sha256.Sum256([]byte(username))
		providedPassword := sha256.Sum256([]byte(password))
		usernameMatches := subtle.ConstantTimeCompare(providedUsername[:], usernameHash[:])
		passwordMatches := subtle.ConstantTimeCompare(providedPassword[:], passwordHash[:])
		if !ok || usernameMatches != 1 || passwordMatches != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Login Required", charset="UTF-8"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func datePrefix(value any) string {
	// Extract the date portion of a block's timestamp for its overlay.
	text, _ := value.(string)
	if len(text) > 10 {
		return text[:10]
	}
	return text
}

func serverError(w http.ResponseWriter, err error) {
	// Log the underlying failure without exposing its details in the HTTP response.
	log.Print(err)
	http.Error(w, "Internal server error", http.StatusInternalServerError)
}
