package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"

	"github.com/chamithkaveesha/Chess/internal/store"
)

const nameAttempts = 5

// UserCreator is the part of the store that guest accounts need.
type UserCreator interface {
	CreateUser(ctx context.Context, name string) (store.User, error)
}

type guestResponse struct {
	Token  string `json:"token"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Rating int    `json:"rating"`
}

// GuestHandler serves POST /api/guest: it creates a user with a random name
// and returns their token.
func GuestHandler(users UserCreator, signer *Signer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := createGuest(r.Context(), users)
		if err != nil {
			slog.Error("create guest", "err", err)
			http.Error(w, "could not create a guest account", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(guestResponse{
			Token: signer.Sign(u.ID), ID: u.ID, Name: u.Name, Rating: u.Rating,
		})
	}
}

func createGuest(ctx context.Context, users UserCreator) (store.User, error) {
	for range nameAttempts {
		u, err := users.CreateUser(ctx, randomName())
		if !errors.Is(err, store.ErrNameTaken) {
			return u, err
		}
	}
	return store.User{}, fmt.Errorf("no free name after %d attempts", nameAttempts)
}

var (
	adjectives = []string{"Bold", "Brave", "Bright", "Calm", "Clever", "Eager", "Gentle", "Keen", "Lucky", "Nimble", "Patient", "Quick", "Quiet", "Sharp", "Steady", "Wise"}
	nouns      = []string{"Badger", "Bishop", "Castle", "Falcon", "Fox", "Gambit", "Heron", "Knight", "Lynx", "Otter", "Panda", "Pawn", "Raven", "Rook", "Tiger", "Wolf"}
)

// randomName returns a name like "QuietRook48213".
func randomName() string {
	return fmt.Sprintf("%s%s%05d",
		adjectives[rand.IntN(len(adjectives))], nouns[rand.IntN(len(nouns))], rand.IntN(100_000))
}
