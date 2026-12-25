package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/gestgo/gest/package/common/config"
	"github.com/gestgo/gest/package/common/config/loader"
)

type app struct {
	Server struct {
		Host string `mapstructure:"host"`
		Port int    `mapstructure:"port"`
		Name string `mapstructure:"name"`
	} `mapstructure:"server"`
	Tags map[string]string `mapstructure:"tags"`
}

func TestPrecedence(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(file, []byte("server: {host: file, port: 1, name: file}\ntags: {a: x}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_SERVER_PORT", "2")
	t.Setenv("APP_SERVER_NAME", "env")
	flags := pflag.NewFlagSet("t", pflag.ContinueOnError)
	flags.String("server.host", "flag default", "")
	flags.String("server.name", "", "")
	if err := flags.Parse([]string{"--server.name=flag"}); err != nil {
		t.Fatal(err)
	}
	c := config.New[app](loader.NewFileLoader(file, "yaml"), loader.NewEnvLoader("APP"), loader.NewFlagLoader(flags))
	if err := c.Load(); err != nil {
		t.Fatal(err)
	}
	if s := c.Get().Server; s.Host != "file" || s.Port != 2 || s.Name != "flag" || c.Get().Tags["a"] != "x" {
		t.Errorf("config = %+v", c.Get())
	}
	bad := errors.New("bad")
	if err := c.WithValidator(config.ValidatorFunc[app](func(*app) error { return bad })).Load(); !errors.Is(err, bad) {
		t.Errorf("err = %v", err)
	}
}

func TestMergeKeepsTimes(t *testing.T) {
	type s struct {
		At time.Time
		N  *int
	}
	now, n := time.Now(), 5
	dst := &s{N: new(int)}
	if err := config.DefaultMerge(dst, &s{At: now, N: &n}); err != nil || !dst.At.Equal(now) || *dst.N != 5 {
		t.Errorf("merged = %+v %v", dst, err)
	}
}

func TestEnvKeys(t *testing.T) {
	type base struct {
		Region string `mapstructure:"region"`
	}
	type s struct {
		base `mapstructure:",squash"` // unexported: ignored
		Base struct {
			Zone string `mapstructure:"zone,omitempty"`
		} `mapstructure:",squash"`
	}
	t.Setenv("ZONE", "a")
	var got s
	if err := loader.NewEnvLoader("").Load(&got); err != nil || got.Base.Zone != "a" {
		t.Errorf("got %+v %v", got, err)
	}
}
