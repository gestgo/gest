package zap_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	uzap "go.uber.org/zap"

	"github.com/gestgo/gest/package/common/log/adapter/zap"
	"github.com/gestgo/gest/package/common/log/core"
)

func TestOutput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	l, err := zap.NewWithOptions(zap.WithLevel(core.WarnLevel), zap.WithOutputPaths(file), zap.WithZapOptions(uzap.Fields(uzap.String("app", "demo"))))
	if err != nil {
		t.Fatal(err)
	}
	l.Infow("hidden")
	l.With("k", 1).Warnw("shown")
	s, err := zap.NewSlog(zap.Config{OutputPaths: []string{file}})
	if err != nil {
		t.Fatal(err)
	}
	s.Info("from slog", "k", 2)
	b, _ := os.ReadFile(file)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("log = %s", b)
	}
	for _, want := range []string{`"msg":"shown"`, `"app":"demo"`, `"k":1`, `zap_test.go:`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("%s misses %s", lines[0], want)
		}
	}
	if !strings.Contains(lines[1], `"msg":"from slog"`) || !strings.Contains(lines[1], `zap_test.go:`) {
		t.Errorf("slog line = %s", lines[1])
	}
}
