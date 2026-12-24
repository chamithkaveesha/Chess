package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const minSecretLen = 32

var ErrBadToken = errors.New("invalid token")

// Signer makes and checks tokens of the form "<user id>.<HMAC-SHA256>".
// Tokens do not expire: a guest has no other way back into their account.
type Signer struct {
	secret []byte
}

func NewSigner(secret string) (*Signer, error) {
	if len(secret) < minSecretLen {
		return nil, fmt.Errorf("the token secret must be at least %d characters", minSecretLen)
	}
	return &Signer{secret: []byte(secret)}, nil
}

func (s *Signer) Sign(userID string) string {
	return userID + "." + base64.RawURLEncoding.EncodeToString(s.mac(userID))
}

// Verify returns the user id in the token, or ErrBadToken if this server's
// secret did not sign it.
func (s *Signer) Verify(token string) (string, error) {
	userID, sig, ok := strings.Cut(token, ".")
	if !ok {
		return "", ErrBadToken
	}
	mac, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(mac, s.mac(userID)) {
		return "", ErrBadToken
	}
	return userID, nil
}

func (s *Signer) mac(userID string) []byte {
	h := hmac.New(sha256.New, s.secret)
	h.Write([]byte(userID))
	return h.Sum(nil)
}
