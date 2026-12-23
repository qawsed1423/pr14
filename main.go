package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

type noteTitle struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type listResponse struct {
	Notes             []Note `json:"notes"`
	NextCursorCreated string `json:"next_cursor_created,omitempty"`
	NextCursorID      int64  `json:"next_cursor_id,omitempty"`
}

var db *sql.DB
var insertStmt *sql.Stmt

func main() {
	var err error
	db, err = sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(10)      // По результатам тестирования
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		log.Fatal(err)
	}

	insertStmt, err = db.PrepareContext(context.Background(), `
  INSERT INTO notes (title, content) VALUES ($1, $2) RETURNING id`)
	if err != nil {
		log.Fatal(err)
	}
	defer insertStmt.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /notes", handleCreate)
	mux.HandleFunc("GET /notes", handleListKeyset)
	mux.HandleFunc("GET /notes/offset", handleListOffset)
	mux.HandleFunc("GET /notes/batch", handleBatch)
	mux.HandleFunc("GET /notes/{id}", handleGet)
	mux.HandleFunc("GET /search", handleSearch)
	mux.HandleFunc("POST /notes/bulk", handleBulk)

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func parseLimit(q string) int {
	limit := 20
	if q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	return limit
}

func handleCreate(w http.ResponseWriter, r *http.Request) {
	var n Note
	if err := json.NewDecoder(r.Body).Decode(&n); err != nil || n.Title == "" {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var id int64
	if err := insertStmt.QueryRowContext(r.Context(), n.Title, n.Content).Scan(&id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n.ID = id
	writeJSON(w, http.StatusCreated, n)
}

// GET /notes?limit=20&cursor_created=...&cursor_id=... — keyset-пагинация
func handleListKeyset(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit := parseLimit(r.URL.Query().Get("limit"))
	curCreated := r.URL.Query().Get("cursor_created")
	curID := r.URL.Query().Get("cursor_id")

	var (
		rows *sql.Rows
		err  error
	)
	if curCreated != "" {
		seenCreated, perr := time.Parse(time.RFC3339Nano, curCreated)
		if perr != nil {
			http.Error(w, "bad cursor_created", http.StatusBadRequest)
			return
		}
		seenID, _ := strconv.ParseInt(curID, 10, 64)
		rows, err = db.QueryContext(ctx, `
SELECT id, title, content, created_at
FROM notes
WHERE (created_at, id) < ($1, $2)
ORDER BY created_at DESC, id DESC
LIMIT $3`, seenCreated, seenID, limit)
	} else {
		rows, err = db.QueryContext(ctx, `
SELECT id, title, content, created_at
FROM notes
ORDER BY created_at DESC, id DESC
LIMIT $1`, limit)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	resp := listResponse{Notes: []Note{}}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Title, &n.Content, &n.CreatedAt); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.Notes = append(resp.Notes, n)
	}
	if len(resp.Notes) > 0 {
		last := resp.Notes[len(resp.Notes)-1]
		resp.NextCursorCreated = last.CreatedAt.Format(time.RFC3339Nano)
		resp.NextCursorID = last.ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// GET /notes/offset?offset=190000&limit=20 — «плохая» версия для сравнения
func handleListOffset(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit := parseLimit(r.URL.Query().Get("limit"))
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 {
		http.Error(w, "bad offset", http.StatusBadRequest)
		return
	}
	rows, err := db.QueryContext(ctx, `
SELECT id, title, content, created_at
FROM notes
ORDER BY created_at DESC, id DESC
OFFSET $1 LIMIT $2`, offset, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	resp := listResponse{Notes: []Note{}}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Title, &n.Content, &n.CreatedAt); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.Notes = append(resp.Notes, n)
	}
	writeJSON(w, http.StatusOK, resp)
}

// GET /notes/1
func handleGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	var n Note
	err = db.QueryRowContext(r.Context(), `
SELECT id, title, content, created_at FROM notes WHERE id = $1`, id).
		Scan(&n.ID, &n.Title, &n.Content, &n.CreatedAt)
	if err == sql.ErrNoRows {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

// GET /notes/batch?ids=1,2,3 — батчинг вместо N запросов
func handleBatch(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	for _, s := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if s == "" {
			continue
		}
		id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			http.Error(w, "bad ids", http.StatusBadRequest)
			return
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		http.Error(w, "bad ids", http.StatusBadRequest)
		return
	}
	rows, err := db.QueryContext(r.Context(), `
SELECT id, title FROM notes WHERE id = ANY($1)`, ids)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	out := []noteTitle{}
	for rows.Next() {
		var n noteTitle
		if err := rows.Scan(&n.ID, &n.Title); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, n)
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /search?q=redis — полнотекстовый поиск по GIN-индексу
func handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		http.Error(w, "bad q", http.StatusBadRequest)
		return
	}
	rows, err := db.QueryContext(r.Context(), `
SELECT id, title
FROM notes
WHERE to_tsvector('simple', title) @@ plainto_tsquery('simple', $1)
LIMIT 20`, q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	out := []noteTitle{}
	for rows.Next() {
		var n noteTitle
		if err := rows.Scan(&n.ID, &n.Title); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, n)
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /notes/bulk — несколько заметок одной транзакцией
func handleBulk(w http.ResponseWriter, r *http.Request) {
	var items []Note
	if err := json.NewDecoder(r.Body).Decode(&items); err != nil || len(items) == 0 {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	for _, n := range items {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO notes (title, content) VALUES ($1, $2)`, n.Title, n.Content); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int{"inserted": len(items)})
}
