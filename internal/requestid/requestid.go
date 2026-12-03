// Package requestid carries a request ID through a context.
package requestid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

const idBytes = 8

type key struct{}

// New returns a random request ID.
func New() string {
	b := make([]byte, idBytes)
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

// With returns a context carrying id.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, key{}, id)
}

// From returns the request ID in ctx, or "" when there is none.
func From(ctx context.Context) string {
	id, ok := ctx.Value(key{}).(string)
	if !ok {
		return ""
	}

	return id
}
