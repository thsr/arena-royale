// Keep this app flat and procedural. Read main and each handler from top to bottom:
// startup in main, one function per handler, and small helpers for repeated work.
// Treat application-level OOP with an allergy. Structs hold data; ordinary functions
// perform operations. Do not attach behavior to records through receiver methods or mimic
// classes with constructors, embedded types, function fields, or dependency bundles.
// Do not introduce application/controller objects, services, repositories,
// factories, interface hierarchies, or dependency-injection scaffolding. Avoid
// getters, setters, and chains of helper calls that obscure the actual operations.
// Using database/sql, net/http, and other library types and methods is normal;
// the restriction concerns our application architecture, not Go's library APIs.
// Extract a function only when it removes meaningful repetition or isolates a
// concrete responsibility that makes the whole easier to follow. Keep business
// decisions visible; do not recreate OOP layers using free functions instead.
//
// Read and parse route and query parameters at the top of each handler. Keep the
// SQL, row decoding, page assembly, and response handling visible in that handler.
// Return early on errors instead of nesting the successful path. Keep constants
// local when only one handler uses them.
//
// Keep SQL inline and parameterize request values. Prefer joins and aggregation
// to extra queries, lookup maps, and assembly passes when they express the result
// clearly. Preserve block-level pagination and distinguish eligibility joins from
// joins that collect related data. Do not hide these decisions behind helpers.
//
// Separate meaningful steps with blank lines and short one-line comments such as
// "Populate page.Blocks" or "Build page navigation".
// Read the contents, context, style, voice of the comments: they serve to separate
// groups or blocks of logic that works towards the same business result. For example
// notice how inside `func blocks()` we delimit "Populate page.ThisChannel"
// then "Populate page.Blocks" etc. Each of these page.* are raw materials for the
// final purpose of the func: i.e. serving the blocks template. Regroup code when
// its purpose changes rather than retaining old comment boundaries. Do not narrate
// every statement or repeat the implementation in prose. Use inline comments only
// for non-obvious constraints or exceptions.
//
// Prefer standard library packages, adding dependencies only for concrete needs.
// Preserve template markup, CSS, and layout unless a change is required or
// explicitly requested.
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

type Block struct {
	ID          int64
	Type        string
	Neo4jData   map[string]any
	ConnectedAt string
	Channels    []Block
}

type Page struct {
	Blocks             []Block
	Channels           []Block
	ThisChannel        *Block
	PaginationPrevious string
	PaginationNext     string
}

var db *sql.DB
var views *template.Template
var usernameHash [32]byte
var passwordHash [32]byte
var arenaUserID int64

func main() {
	// Load .env settings
	err := godotenv.Load(".env")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Fatal(err)
		}
	}
	// Reject missing envs
	for _, name := range []string{"BASIC_AUTH_USERNAME", "BASIC_AUTH_PASSWORD", "ARENA_USER_ID", "R2_S3_API", "R2_KEY_ID", "R2_SECRET", "R2_ARCHIVE_BUCKET"} {
		if os.Getenv(name) == "" {
			log.Fatalf("%s must be set", name)
		}
	}
	// Parse ARENA_USER_ID for sidebar
	arenaUserID, err = strconv.ParseInt(os.Getenv("ARENA_USER_ID"), 10, 64)
	if err != nil || arenaUserID < 1 {
		log.Fatal("ARENA_USER_ID must be a positive integer")
	}

	// Basic auth settings
	usernameHash = sha256.Sum256([]byte(os.Getenv("BASIC_AUTH_USERNAME")))
	passwordHash = sha256.Sum256([]byte(os.Getenv("BASIC_AUTH_PASSWORD")))

	// Validate the R2 endpoint and load the settings used to sign media links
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

	// Open the existing database for reads and backup writes
	databasePath := os.Getenv("SQLITE_PATH")
	if databasePath == "" {
		databasePath = "db.sqlite"
	}
	databasePath, err = filepath.Abs(databasePath)
	if err != nil {
		log.Fatal(err)
	}
	databaseURL := url.URL{Scheme: "file", Path: databasePath}
	databaseURL.RawQuery = "mode=rw&_foreign_keys=on&_busy_timeout=5000"
	db, err = sql.Open("sqlite3", databaseURL.String())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		log.Fatal(err)
	}

	// Parse the page templates into views and register formatting funcs
	views, err = template.New("layout.html").Funcs(template.FuncMap{
		"lower": strings.ToLower,
		"date":  datePrefix,
	}).ParseFiles("html/layout.html", "html/block.html")
	if err != nil {
		log.Fatal(err)
	}

	// Routing, basic auth and serve
	mux := http.NewServeMux()
	mux.HandleFunc("POST /backup", backupUser)
	mux.HandleFunc("GET /blocks", blocks)
	mux.HandleFunc("GET /blocks/{page}", blocks)
	mux.HandleFunc("GET /blocks/c/{channel}", blocks)
	mux.HandleFunc("GET /blocks/c/{channel}/{page}", blocks)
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
	const blocksPerPage = 500

	pageArgument := r.PathValue("page")
	channelArgument := r.PathValue("channel")
	nsfwArgument := r.URL.Query().Get("nsfw")

	pageNumber := 1
	if pageArgument != "" {
		var err error
		pageNumber, err = strconv.Atoi(pageArgument)
		if err != nil || pageNumber < 1 {
			http.Error(w, "Invalid page", http.StatusBadRequest)
			return
		}
	}
	channelID := int64(0)
	if channelArgument != "" {
		var err error
		channelID, err = strconv.ParseInt(channelArgument, 10, 64)
		if err != nil || channelID < 1 {
			http.Error(w, "Invalid channel", http.StatusBadRequest)
			return
		}
	}

	// Calculate offset without overflowing the SQL pagination int
	if pageNumber-1 > int(^uint(0)>>1)/blocksPerPage {
		http.Error(w, "Page is too large", http.StatusBadRequest)
		return
	}
	offset := (pageNumber - 1) * blocksPerPage

	// Populate page.ThisChannel with the selected channel, 404 if missing
	var page Page
	if channelID != 0 {
		channel := Block{}
		var properties []byte
		err := db.QueryRowContext(r.Context(), `
			select id, type, coalesce(neo4j_data, '{}')
			from blocks
			where id = ? and type = 'Channel'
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

	// Select current blocks and with their parent channels
	membershipFilter := "json_extract(C.neo4j_data, '$.status') <> 'private'"
	var filterArguments []any
	if nsfwArgument != "" {
		membershipFilter = "1 = 1"
	}
	if channelID != 0 {
		membershipFilter = "C.id = ?"
		filterArguments = append(filterArguments, channelID)
	}
	rows, err := db.QueryContext(r.Context(), `
		select
			B.id,
			B.type,
			coalesce(B.neo4j_data, '{}'),
			coalesce(max(CON.connected_at), '') as connected_at,
			json_group_array(
				distinct json_object(
					'ID', PARC.id,
					'Type', PARC.type,
					'Neo4jData', json(coalesce(PARC.neo4j_data, '{}'))
				) order by PARC.id
			) as channels
		from blocks B
		join connections CON on B.id = CON.child_id
		join blocks C on CON.channel_id = C.id and C.type = 'Channel'
		join connections PAR on B.id = PAR.child_id
		join blocks PARC on PARC.id = PAR.channel_id and PARC.type = 'Channel'
		where `+membershipFilter+`
		group by B.id
		order by max(CON.connected_at) desc, B.id desc
		limit ?
		offset ?
	`, append(filterArguments, blocksPerPage, offset)...)
	if err != nil {
		serverError(w, err)
		return
	}

	// Populate page.Blocks
	for rows.Next() {
		var block Block
		var properties, channels []byte
		if err := rows.Scan(&block.ID, &block.Type, &properties, &block.ConnectedAt, &channels); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(properties, &block.Neo4jData); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(channels, &block.Channels); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		if err := downloadProps(block.Neo4jData); err != nil {
			rows.Close()
			serverError(w, err)
			return
		}
		page.Blocks = append(page.Blocks, block)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		serverError(w, err)
		return
	}

	// Sidebar: populate page.Channels
	rows, err = db.QueryContext(r.Context(), `
		select id, type, coalesce(neo4j_data, '{}')
		from blocks
		where type = 'Channel'
			and json_extract(neo4j_data, '$.owner_id') = ?
		order by json_extract(neo4j_data, '$.added_to_at') desc, id desc
	`, arenaUserID)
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

	// Build page navigation
	paginationPath := "/blocks"
	if channelID != 0 {
		paginationPath += "/c/" + strconv.FormatInt(channelID, 10)
	}
	if pageNumber != 1 {
		page.PaginationPrevious = paginationPath + "/" + strconv.Itoa(pageNumber-1)
	}
	if len(page.Blocks) == blocksPerPage {
		page.PaginationNext = paginationPath + "/" + strconv.Itoa(pageNumber+1)
	}

	// Render
	var output bytes.Buffer
	if err := views.ExecuteTemplate(&output, "layout.html", page); err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = output.WriteTo(w)
}

func jsonBlock(w http.ResponseWriter, r *http.Request) {
	// Parse the block ID from the route
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Invalid block ID", http.StatusBadRequest)
		return
	}

	// Read the block properties, 404 if does not exist
	var properties []byte
	err = db.QueryRowContext(r.Context(), "SELECT coalesce(neo4j_data, '{}') FROM blocks WHERE id = ?", id).Scan(&properties)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	// Sign the archived media URLs in data and return JSON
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
	// Extract the date portion of a timestamp
	text, _ := value.(string)
	if len(text) > 10 {
		return text[:10]
	}
	return text
}

func serverError(w http.ResponseWriter, err error) {
	// Log failure without exposing details
	log.Print(err)
	http.Error(w, "Internal server error", http.StatusInternalServerError)
}
