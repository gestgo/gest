package redis_test

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/gestgo/gest/package/extension/msg"
	"github.com/gestgo/gest/package/extension/msg/msgtest"
	gestredis "github.com/gestgo/gest/package/extension/msg/redis"
)

func TestSuite(t *testing.T) {
	addr := miniredis.RunT(t).Addr()
	msgtest.Suite{New: func(testing.TB, ...string) msg.Driver {
		return gestredis.New(&redis.UniversalOptions{Addrs: []string{addr}})
	}}.Run(t)
}

func TestStoredEventsAreRefused(t *testing.T) {
	err := gestredis.New(&redis.UniversalOptions{}).Publish(context.Background(), msg.Message{})
	if err == nil || !strings.Contains(err.Error(), "msg.NotStored") {
		t.Errorf("err = %v", err)
	}
}
