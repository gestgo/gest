package gorm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/gestgo/gest/package/core/repository"
	gestgorm "github.com/gestgo/gest/package/technique/gorm"
)

type user struct {
	ID   uint
	Name string
	Age  int
}

func TestRepository(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/t.db"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}
	if err := db.AutoMigrate(&user{}); err != nil {
		t.Fatal(err)
	}
	r := gestgorm.New[user](db)
	if err := errors.Join(r.CreateOne(ctx, &user{Name: "a", Age: 3}), r.CreateMany(ctx, []*user{{Name: "b", Age: 2}, {Name: "c", Age: 2}, {Name: "d", Age: 1}}), r.CreateMany(ctx, nil)); err != nil {
		t.Fatal(err)
	}
	page, err := r.FindAll(ctx, nil, repository.FindOptions{Offset: 1, Limit: 2, Sort: []repository.Order{{Field: "age"}, {Field: "name", Desc: true}}})
	if err != nil || len(page) != 2 || page[0].Name != "c" || page[1].Name != "b" {
		t.Errorf("page = %+v %v", page, err)
	}
	if _, err := r.FindAll(ctx, nil, repository.FindOptions{Sort: []repository.Order{{Field: "age; DROP TABLE users"}}}); err == nil {
		t.Error("an injected sort field must be an unknown column")
	}
	if u, err := r.UpdateOne(ctx, map[string]any{"age": 2}, map[string]any{"age": 0}); err != nil || u.Name != "b" || u.Age != 0 {
		t.Errorf("updated = %+v %v", u, err)
	}
	if n, _ := r.Count(ctx, map[string]any{"age": 2}); n != 1 {
		t.Errorf("UpdateOne changed more than one record: %d left", n)
	}
	if u, err := r.Upsert(ctx, map[string]any{"name": "a"}, &user{Name: "a2"}); err != nil || u.ID != 1 {
		t.Errorf("upsert existing = %+v %v", u, err)
	}
	if u, err := r.Upsert(ctx, map[string]any{"name": "new"}, &user{Name: "new"}); err != nil || u.ID != 5 {
		t.Errorf("upsert new = %+v %v", u, err)
	}
	if u, err := r.DeleteOne(ctx, map[string]any{"name": "a2"}); err != nil || u.ID != 1 {
		t.Errorf("deleted = %+v %v", u, err)
	}
	for _, f := range []func() error{
		func() error { _, err := r.FindOne(ctx, map[string]any{"name": "x"}); return err },
		func() error {
			_, err := r.UpdateOne(ctx, map[string]any{"name": "x"}, map[string]any{"age": 1})
			return err
		},
		func() error { _, err := r.DeleteOne(ctx, map[string]any{"name": "x"}); return err },
	} {
		if err := f(); !errors.Is(err, repository.ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	}
	for _, q := range []any{nil, map[string]any{}, "", user{}} {
		if _, err := r.DeleteMany(ctx, q); err == nil {
			t.Errorf("DeleteMany(%#v) must be refused", q)
		}
	}
	if n, err := r.DeleteMany(ctx, "age < 100"); err != nil || n != 4 {
		t.Errorf("deleted %d %v", n, err)
	}
}
