package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chamithkaveesha/Chess/internal/store"
)

func newSigner(t *testing.T, secret string) *Signer {
	t.Helper()
	s, err := NewSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestToken(t *testing.T) {
	s := newSigner(t, strings.Repeat("a", 32))
	token := s.Sign("user-1")

	if id, err := s.Verify(token); err != nil || id != "user-1" {
		t.Fatalf("Verify = %q, %v; want user-1", id, err)
	}

	_, sig, _ := strings.Cut(token, ".")
	bad := map[string]string{
		"empty":           "",
		"no signature":    "user-1",
		"empty signature": "user-1.",
		"other user":      "user-2." + sig,
		"not base64":      "user-1.!!!",
		"other secret":    newSigner(t, strings.Repeat("b", 32)).Sign("user-1"),
	}
	for name, token := range bad {
		if _, err := s.Verify(token); !errors.Is(err, ErrBadToken) {
			t.Errorf("%s: got %v, want ErrBadToken", name, err)
		}
	}
}

func TestShortSecretIsRefused(t *testing.T) {
	if _, err := NewSigner("short"); err == nil {
		t.Error("a short secret was accepted")
	}
}

// fakeUsers reports the first `taken` names as taken.
type fakeUsers struct {
	taken int
	calls int
}

func (f *fakeUsers) CreateUser(_ context.Context, name string) (store.User, error) {
	f.calls++
	if f.calls <= f.taken {
		return store.User{}, store.ErrNameTaken
	}
	return store.User{ID: "user-1", Name: name, Rating: 1200}, nil
}

func TestGuestHandler(t *testing.T) {
	signer := newSigner(t, strings.Repeat("a", 32))
	post := func(users UserCreator) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		GuestHandler(users, signer)(rec, httptest.NewRequest(http.MethodPost, "/api/guest", nil))
		return rec
	}

	rec := post(&fakeUsers{taken: 2}) // retries with another name
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201", rec.Code)
	}
	var got guestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if id, err := signer.Verify(got.Token); err != nil || id != "user-1" {
		t.Errorf("token is for %q (%v), want user-1", id, err)
	}
	if got.Name == "" || got.Rating != 1200 {
		t.Errorf("unexpected user %+v", got)
	}

	if rec := post(&fakeUsers{taken: 1000}); rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d when every name is taken, want 500", rec.Code)
	}
}
