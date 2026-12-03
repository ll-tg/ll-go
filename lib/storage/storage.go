// Package storage defines the optional application-owned persistence boundary.
// ll-go never creates or manages an application database.
package storage

import "context"

// Store is intentionally small. Implementations belong to the bot developer.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, value []byte) error
	Delete(ctx context.Context, key string) error
}
