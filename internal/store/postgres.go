package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrNameTaken = errors.New("name is already taken")
)

const uniqueViolation = "23505" // PostgreSQL error code

// User is a player account.
type User struct {
	ID     string
	Name   string
	Rating int
}

// FinishedGame is a row of the games table.
type FinishedGame struct {
	ID          string
	White       User // with the rating before the game
	Black       User
	TimeControl string
	Result      string
	Reason      string
	PGN         string
	StartedAt   time.Time
	EndedAt     time.Time
}

// DB runs the PostgreSQL queries.
type DB struct {
	pool *pgxpool.Pool
}

func NewDB(pool *pgxpool.Pool) *DB { return &DB{pool: pool} }

// CreateUser adds a user with the starting rating. It returns ErrNameTaken if
// another user has the name.
func (db *DB) CreateUser(ctx context.Context, name string) (User, error) {
	u := User{Name: name}
	err := db.pool.QueryRow(ctx,
		`INSERT INTO users (name) VALUES ($1) RETURNING id::text, rating`, name,
	).Scan(&u.ID, &u.Rating)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == uniqueViolation {
		return User{}, ErrNameTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	return u, nil
}

// GetUser returns ErrNotFound if there is no user with this id.
func (db *DB) GetUser(ctx context.Context, id string) (User, error) {
	u := User{ID: id}
	err := db.pool.QueryRow(ctx,
		`SELECT name, rating FROM users WHERE id = $1`, id,
	).Scan(&u.Name, &u.Rating)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

// SaveGame stores a finished game. Saving the same game again does nothing, so
// it is safe to retry.
//
// Ratings do not change yet: Elo arrives in week 2, and until then the ratings
// before and after are the same.
func (db *DB) SaveGame(ctx context.Context, g FinishedGame) error {
	_, err := db.pool.Exec(ctx, `
		INSERT INTO games (
			id, white_id, black_id, time_control, result, reason,
			white_rating_before, white_rating_after,
			black_rating_before, black_rating_after,
			pgn, started_at, ended_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $8, $8, $9, $10, $11)
		ON CONFLICT (id) DO NOTHING`,
		g.ID, g.White.ID, g.Black.ID, g.TimeControl, g.Result, g.Reason,
		g.White.Rating, g.Black.Rating, g.PGN, g.StartedAt, g.EndedAt,
	)
	if err != nil {
		return fmt.Errorf("save game: %w", err)
	}
	return nil
}
