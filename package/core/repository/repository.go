// Package repository defines the storage interface implemented by the gorm and
// mongo packages.
package repository

import (
	"context"
	"errors"
)

// ErrNotFound is returned when no record matches.
var ErrNotFound = errors.New("repository: record not found")

// Order sorts by one field.
type Order struct {
	Field string
	Desc  bool
}

// FindOptions narrows FindAll. The zero value returns everything.
type FindOptions struct {
	Offset int64
	Limit  int64 // 0 means no limit
	Sort   []Order
}

// Repository stores values of T. The query argument is what the underlying
// library accepts, such as a bson.M or a gorm condition. An empty query is
// refused by the methods that change several records.
type Repository[T any] interface {
	CreateOne(ctx context.Context, data *T) error
	CreateMany(ctx context.Context, data []*T) error
	// FindOne returns ErrNotFound when nothing matches.
	FindOne(ctx context.Context, query any) (*T, error)
	FindAll(ctx context.Context, query any, opts FindOptions) ([]*T, error)
	Count(ctx context.Context, query any) (int64, error)
	// UpdateOne changes the first match and returns it as stored afterwards,
	// or ErrNotFound.
	UpdateOne(ctx context.Context, query, changes any) (*T, error)
	UpdateMany(ctx context.Context, query, changes any) (int64, error)
	// Upsert replaces the first match with data, or inserts data.
	Upsert(ctx context.Context, query any, data *T) (*T, error)
	// DeleteOne deletes the first match and returns it, or ErrNotFound.
	DeleteOne(ctx context.Context, query any) (*T, error)
	DeleteMany(ctx context.Context, query any) (int64, error)
}
