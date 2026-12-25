package cache_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/gestgo/gest/package/technique/cache"
)

type user struct{ Name string }

func TestStores(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	for name, tc := range map[string]struct {
		s    cache.Store
		pass func()
	}{
		"memory": {cache.NewMemory(time.Minute), func() { time.Sleep(30 * time.Millisecond) }},
		"redis":  {cache.NewRedis(client, "app:"), func() { mr.FastForward(time.Second) }},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, c := context.Background(), cache.New[user](tc.s)
			if _, found, err := c.Get(ctx, "a"); found || err != nil {
				t.Error(found, err)
			}
			if err := errors.Join(c.Set(ctx, "a", user{"An"}, 0), c.Set(ctx, "b", user{"Binh"}, 20*time.Millisecond), c.Set(ctx, "c", user{}, 0), c.Delete(ctx, "c", "nope")); err != nil {
				t.Fatal(err)
			}
			tc.pass()
			for key, want := range map[string]bool{"a": true, "b": false, "c": false} {
				if v, found, err := c.Get(ctx, key); found != want || err != nil || want && v.Name != "An" {
					t.Errorf("%s = %v %v %v", key, v, found, err)
				}
			}
		})
	}
	if !mr.Exists("app:a") {
		t.Error("prefix not applied")
	}
}

func TestGetOrLoad(t *testing.T) {
	ctx, c := context.Background(), cache.New[*user](cache.NewMemory(time.Minute))
	var loads atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			v, err := c.GetOrLoad(ctx, "k", time.Minute, func(context.Context) (*user, error) {
				loads.Add(1)
				time.Sleep(20 * time.Millisecond)
				return &user{"An"}, nil
			})
			if err != nil || v.Name != "An" {
				t.Error(v, err)
			}
		})
	}
	wg.Wait()
	if loads.Load() != 1 {
		t.Errorf("loaded %d times", loads.Load())
	}
	boom := errors.New("boom")
	if _, err := c.GetOrLoad(ctx, "bad", time.Minute, func(context.Context) (*user, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Error(err)
	}
	if v, err := c.GetOrLoad(ctx, "bad", time.Minute, func(context.Context) (*user, error) { return &user{"ok"}, nil }); err != nil || v.Name != "ok" {
		t.Error("errors must not be cached:", v, err)
	}
}
