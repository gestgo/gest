package mongo_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/gestgo/gest/package/core/repository"
	gestmongo "github.com/gestgo/gest/package/technique/mongo"
)

type user struct {
	ID   string `bson:"_id"`
	Name string `bson:"name"`
	Age  int    `bson:"age"`
}

func TestRepository(t *testing.T) {
	url := os.Getenv("GEST_MONGO_URL")
	if url == "" {
		t.Skip("set GEST_MONGO_URL to run, for example mongodb://localhost:27017")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(url))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(ctx)
	db := client.Database(fmt.Sprintf("gest_test_%d", time.Now().UnixNano()))
	defer db.Drop(ctx)
	r := gestmongo.New[user](db.Collection("users"))

	if err := errors.Join(r.CreateOne(ctx, &user{"1", "a", 3}), r.CreateMany(ctx, []*user{{"2", "b", 2}, {"3", "c", 2}, {"4", "d", 1}}), r.CreateMany(ctx, nil)); err != nil {
		t.Fatal(err)
	}
	page, err := r.FindAll(ctx, nil, repository.FindOptions{Offset: 1, Limit: 2, Sort: []repository.Order{{Field: "age"}, {Field: "name", Desc: true}}})
	if err != nil || len(page) != 2 || page[0].Name != "c" || page[1].Name != "b" {
		t.Errorf("page = %+v %v", page, err)
	}
	if u, err := r.UpdateOne(ctx, bson.M{"_id": "2"}, bson.M{"age": 0}); err != nil || u.Age != 0 || u.Name != "b" {
		t.Errorf("updated = %+v %v", u, err)
	}
	if u, err := r.Upsert(ctx, bson.M{"name": "a"}, &user{ID: "other", Name: "a2"}); err != nil || u.ID != "1" || u.Name != "a2" {
		t.Errorf("upsert existing = %+v %v", u, err)
	}
	if u, err := r.Upsert(ctx, bson.M{"_id": "9"}, &user{ID: "9", Name: "new"}); err != nil || u.ID != "9" {
		t.Errorf("upsert new = %+v %v", u, err)
	}
	if _, err := r.UpdateOne(ctx, bson.M{"_id": "x"}, bson.M{"age": 1}); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if n, _ := r.Count(ctx, nil); n != 5 {
		t.Errorf("count = %d", n)
	}
	for _, q := range []any{nil, bson.M{}, bson.D{}} {
		if _, err := r.DeleteMany(ctx, q); !errors.Is(err, gestmongo.ErrEmptyQuery) {
			t.Errorf("DeleteMany(%#v) = %v", q, err)
		}
	}
	if n, err := r.DeleteMany(ctx, bson.M{"age": bson.M{"$lt": 3}}); err != nil || n != 5 {
		t.Errorf("deleted %d %v", n, err)
	}
}
