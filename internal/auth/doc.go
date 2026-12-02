// Package auth creates guest accounts (POST /api/guest) and signs and checks
// their HMAC tokens. There are no passwords to store or protect.
//
// The token travels in the WebSocket "hello" message, never in a URL, so it
// stays out of access logs.
package auth
