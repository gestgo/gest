// Package gorm implements repository.Repository with GORM.
package gorm

import (
	"context"
	"errors"
	"reflect"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/gestgo/gest/package/core/repository"
)

// Repository stores T in the table GORM derives from it. T needs a primary
// key.
type Repository[T any] struct{ db *gorm.DB }

var _ repository.Repository[struct{}] = (*Repository[struct{}])(nil)

// New creates a repository.
func New[T any](db *gorm.DB) *Repository[T] { return &Repository[T]{db: db} }

// WithTx returns a repository that works inside a transaction.
func (r *Repository[T]) WithTx(tx *gorm.DB) *Repository[T] { return &Repository[T]{db: tx} }

func (r *Repository[T]) query(db *gorm.DB, query any) *gorm.DB {
	db = db.Model(new(T))
	if query != nil {
		db = db.Where(query)
	}
	return db
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return repository.ErrNotFound
	}
	return err
}

// CreateOne implements repository.Repository.
func (r *Repository[T]) CreateOne(ctx context.Context, data *T) error {
	return r.db.WithContext(ctx).Create(data).Error
}

// CreateMany implements repository.Repository.
func (r *Repository[T]) CreateMany(ctx context.Context, data []*T) error {
	if len(data) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).CreateInBatches(data, 500).Error
}

// FindOne implements repository.Repository.
func (r *Repository[T]) FindOne(ctx context.Context, query any) (*T, error) {
	return first[T](r.query(r.db.WithContext(ctx), query))
}

func first[T any](db *gorm.DB) (*T, error) {
	out := new(T)
	if err := db.First(out).Error; err != nil {
		return nil, notFound(err)
	}
	return out, nil
}

// FindAll implements repository.Repository.
func (r *Repository[T]) FindAll(ctx context.Context, query any, opts repository.FindOptions) ([]*T, error) {
	db := r.query(r.db.WithContext(ctx), query)
	for _, o := range opts.Sort { // clause.Column quotes the name
		db = db.Order(clause.OrderByColumn{Column: clause.Column{Name: o.Field}, Desc: o.Desc})
	}
	if opts.Offset > 0 {
		db = db.Offset(int(opts.Offset))
	}
	if opts.Limit > 0 {
		db = db.Limit(int(opts.Limit))
	}
	out := []*T{}
	return out, db.Find(&out).Error
}

// Count implements repository.Repository.
func (r *Repository[T]) Count(ctx context.Context, query any) (n int64, err error) {
	return n, r.query(r.db.WithContext(ctx), query).Count(&n).Error
}

// UpdateOne implements repository.Repository. As with GORM itself, zero fields
// of a struct are not written; pass a map to write them.
func (r *Repository[T]) UpdateOne(ctx context.Context, query, changes any) (out *T, err error) {
	return out, r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if out, err = first[T](r.query(tx, query)); err != nil {
			return err
		}
		if err = tx.Model(out).Updates(changes).Error; err != nil {
			return err
		}
		return tx.First(out).Error
	})
}

// UpdateMany implements repository.Repository.
func (r *Repository[T]) UpdateMany(ctx context.Context, query, changes any) (int64, error) {
	if empty(query) {
		return 0, gorm.ErrMissingWhereClause
	}
	res := r.query(r.db.WithContext(ctx), query).Updates(changes)
	return res.RowsAffected, res.Error
}

// Upsert implements repository.Repository. An existing record keeps its
// primary key. Protect against concurrent inserts with a unique index.
func (r *Repository[T]) Upsert(ctx context.Context, query any, data *T) (*T, error) {
	return data, r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		found, err := first[T](r.query(tx, query))
		if errors.Is(err, repository.ErrNotFound) {
			return tx.Create(data).Error
		}
		if err != nil {
			return err
		}
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(data); err != nil {
			return err
		}
		for _, f := range stmt.Schema.PrimaryFields {
			key, _ := f.ValueOf(ctx, reflect.ValueOf(found).Elem())
			if err := f.Set(ctx, reflect.ValueOf(data).Elem(), key); err != nil {
				return err
			}
		}
		return tx.Save(data).Error
	})
}

// DeleteOne implements repository.Repository.
func (r *Repository[T]) DeleteOne(ctx context.Context, query any) (out *T, err error) {
	return out, r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if out, err = first[T](r.query(tx, query)); err != nil {
			return err
		}
		return tx.Delete(out).Error
	})
}

// DeleteMany implements repository.Repository.
func (r *Repository[T]) DeleteMany(ctx context.Context, query any) (int64, error) {
	if empty(query) {
		return 0, gorm.ErrMissingWhereClause
	}
	res := r.query(r.db.WithContext(ctx), query).Delete(new(T))
	return res.RowsAffected, res.Error
}

func empty(query any) bool {
	if query == nil {
		return true
	}
	v := reflect.ValueOf(query)
	return v.IsZero() || v.Kind() == reflect.Map && v.Len() == 0
}
