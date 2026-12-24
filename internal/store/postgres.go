package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/chamithkaveesha/Chess/internal/rating"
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

// FinishedGame is a game to store in the games table.
type FinishedGame struct {
	ID          string
	WhiteID     string
	BlackID     string
	TimeControl string
	Result      string
	Reason      string
	PGN         string
	Unrated     bool // the ratings stay as they are
	StartedAt   time.Time
	EndedAt     time.Time
}

// Ratings are both players' ratings before and after a game.
type Ratings struct {
	WhiteBefore, WhiteAfter int
	BlackBefore, BlackAfter int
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

// FinishGame stores a finished game and, unless it is unrated, updates both
// players' ratings in one transaction. Finishing the same game again changes nothing and returns the
// stored ratings, so it is safe to retry.
func (db *DB) FinishGame(ctx context.Context, g FinishedGame) (Ratings, error) {
	var r Ratings
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		r, err = finishGame(ctx, tx, g)
		return err
	})
	if err != nil {
		return Ratings{}, fmt.Errorf("finish game: %w", err)
	}
	return r, nil
}

func finishGame(ctx context.Context, tx pgx.Tx, g FinishedGame) (Ratings, error) {
	var r Ratings

	score, ok := map[string]float64{"1-0": rating.Win, "1/2-1/2": rating.Draw, "0-1": rating.Loss}[g.Result]
	if !ok {
		return r, fmt.Errorf("unknown result %q", g.Result)
	}

	// Lock both players, always in the same order so that two transactions
	// cannot deadlock. A second attempt for this game waits here, then finds
	// the row below.
	rows, err := tx.Query(ctx,
		`SELECT id::text, rating FROM users WHERE id IN ($1, $2) ORDER BY id FOR UPDATE`,
		g.WhiteID, g.BlackID)
	if err != nil {
		return r, err
	}
	ratings := map[string]int{}
	var id string
	var current int
	if _, err := pgx.ForEachRow(rows, []any{&id, &current}, func() error {
		ratings[id] = current
		return nil
	}); err != nil {
		return r, err
	}
	if len(ratings) != 2 {
		return r, fmt.Errorf("players: %w", ErrNotFound)
	}

	err = tx.QueryRow(ctx, `
		SELECT white_rating_before, white_rating_after, black_rating_before, black_rating_after
		FROM games WHERE id = $1`, g.ID,
	).Scan(&r.WhiteBefore, &r.WhiteAfter, &r.BlackBefore, &r.BlackAfter)
	if !errors.Is(err, pgx.ErrNoRows) {
		return r, err // already finished, or a real error
	}

	r.WhiteBefore, r.BlackBefore = ratings[g.WhiteID], ratings[g.BlackID]
	r.WhiteAfter, r.BlackAfter = r.WhiteBefore, r.BlackBefore
	if !g.Unrated {
		r.WhiteAfter, r.BlackAfter = rating.Update(r.WhiteBefore, r.BlackBefore, score)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO games (
			id, white_id, black_id, time_control, result, reason,
			white_rating_before, white_rating_after,
			black_rating_before, black_rating_after,
			pgn, started_at, ended_at, rated
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		g.ID, g.WhiteID, g.BlackID, g.TimeControl, g.Result, g.Reason,
		r.WhiteBefore, r.WhiteAfter, r.BlackBefore, r.BlackAfter,
		g.PGN, g.StartedAt, g.EndedAt, !g.Unrated,
	); err != nil {
		return r, err
	}
	for id, after := range map[string]int{g.WhiteID: r.WhiteAfter, g.BlackID: r.BlackAfter} {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET rating = $2, games_played = games_played + 1 WHERE id = $1`, id, after,
		); err != nil {
			return r, err
		}
	}
	return r, nil
}
