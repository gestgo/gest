// Package mongo implements repository.Repository with the MongoDB driver.
package mongo

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/gestgo/gest/package/core/repository"
)

// ErrEmptyQuery is returned by UpdateMany and DeleteMany for an empty query.
var ErrEmptyQuery = errors.New("mongo: refusing to change every document; pass a query")

// Repository stores T in a collection.
type Repository[T any] struct{ c *mongo.Collection }

var _ repository.Repository[struct{}] = (*Repository[struct{}])(nil)

// New creates a repository.
func New[T any](c *mongo.Collection) *Repository[T] { return &Repository[T]{c: c} }

func filter(query any) any {
	if query == nil {
		return bson.D{}
	}
	return query
}

func decode[T any](res *mongo.SingleResult) (*T, error) {
	out := new(T)
	if err := res.Decode(out); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repository.ErrNotFound
		}
		return nil, err
	}
	return out, nil
}

// CreateOne implements repository.Repository.
func (r *Repository[T]) CreateOne(ctx context.Context, data *T) error {
	_, err := r.c.InsertOne(ctx, data)
	return err
}

// CreateMany implements repository.Repository.
func (r *Repository[T]) CreateMany(ctx context.Context, data []*T) error {
	if len(data) == 0 {
		return nil
	}
	_, err := r.c.InsertMany(ctx, data)
	return err
}

// FindOne implements repository.Repository.
func (r *Repository[T]) FindOne(ctx context.Context, query any) (*T, error) {
	return decode[T](r.c.FindOne(ctx, filter(query)))
}

// FindAll implements repository.Repository.
func (r *Repository[T]) FindAll(ctx context.Context, query any, opts repository.FindOptions) ([]*T, error) {
	o := options.Find().SetSkip(opts.Offset).SetLimit(opts.Limit)
	if len(opts.Sort) > 0 {
		sort := bson.D{} // ordered, unlike bson.M
		for _, s := range opts.Sort {
			dir := 1
			if s.Desc {
				dir = -1
			}
			sort = append(sort, bson.E{Key: s.Field, Value: dir})
		}
		o.SetSort(sort)
	}
	cur, err := r.c.Find(ctx, filter(query), o)
	if err != nil {
		return nil, err
	}
	out := []*T{}
	return out, cur.All(ctx, &out)
}

// Count implements repository.Repository.
func (r *Repository[T]) Count(ctx context.Context, query any) (int64, error) {
	return r.c.CountDocuments(ctx, filter(query))
}

// set builds an update that never touches _id, which MongoDB does not allow to
// change.
func set(changes any) (bson.D, error) {
	raw, err := bson.Marshal(changes)
	if err != nil {
		return nil, err
	}
	var doc bson.D
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	fields := bson.D{}
	for _, e := range doc {
		if e.Key != "_id" {
			fields = append(fields, e)
		}
	}
	if len(fields) == 0 {
		return nil, errors.New("mongo: nothing to update")
	}
	return bson.D{{Key: "$set", Value: fields}}, nil
}

// UpdateOne implements repository.Repository.
func (r *Repository[T]) UpdateOne(ctx context.Context, query, changes any) (*T, error) {
	update, err := set(changes)
	if err != nil {
		return nil, err
	}
	return decode[T](r.c.FindOneAndUpdate(ctx, filter(query), update, options.FindOneAndUpdate().SetReturnDocument(options.After)))
}

// UpdateMany implements repository.Repository.
func (r *Repository[T]) UpdateMany(ctx context.Context, query, changes any) (int64, error) {
	if err := notEmpty(query); err != nil {
		return 0, err
	}
	update, err := set(changes)
	if err != nil {
		return 0, err
	}
	res, err := r.c.UpdateMany(ctx, query, update)
	if err != nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}

// Upsert implements repository.Repository. An existing document keeps its _id
// and any fields that T does not have.
func (r *Repository[T]) Upsert(ctx context.Context, query any, data *T) (*T, error) {
	update, err := set(data)
	if err != nil {
		return nil, err
	}
	return decode[T](r.c.FindOneAndUpdate(ctx, filter(query), update, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)))
}

// DeleteOne implements repository.Repository.
func (r *Repository[T]) DeleteOne(ctx context.Context, query any) (*T, error) {
	return decode[T](r.c.FindOneAndDelete(ctx, filter(query)))
}

// DeleteMany implements repository.Repository.
func (r *Repository[T]) DeleteMany(ctx context.Context, query any) (int64, error) {
	if err := notEmpty(query); err != nil {
		return 0, err
	}
	res, err := r.c.DeleteMany(ctx, query)
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

func notEmpty(query any) error {
	if query == nil {
		return ErrEmptyQuery
	}
	raw, err := bson.Marshal(query)
	if err != nil {
		return err
	}
	if elems, err := bson.Raw(raw).Elements(); err != nil || len(elems) == 0 {
		return errors.Join(ErrEmptyQuery, err)
	}
	return nil
}
