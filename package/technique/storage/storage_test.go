package storage_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/gestgo/gest/package/technique/storage"
)

func check(t *testing.T, s storage.Storage) {
	t.Helper()
	ctx := context.Background()
	for _, body := range []string{"one", "two"} {
		if err := s.Save(ctx, "a/b.txt", strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		r, err := s.Open(ctx, "a/b.txt")
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(r); string(b) != body {
			t.Errorf("read %q", b)
		}
		r.Close()
	}
	if err := errors.Join(s.Delete(ctx, "a/b.txt"), s.Delete(ctx, "a/b.txt")); err != nil {
		t.Error(err)
	}
	if r, err := s.Open(ctx, "a/b.txt"); !errors.Is(err, fs.ErrNotExist) || r != nil {
		t.Errorf("open missing = %v %v", r, err)
	}
}

func TestLocal(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "files")
	s, err := storage.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(t, s)

	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(base, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../secret", "link/secret", filepath.Join(base, "secret")} {
		if _, err := s.Open(ctx, name); err == nil {
			t.Errorf("opened %s", name)
		}
		if err := s.Save(ctx, name, strings.NewReader("y")); err == nil {
			t.Errorf("saved %s", name)
		}
		if err := s.Delete(ctx, name); err == nil {
			t.Errorf("deleted %s", name)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Save(cancelled, "partial", strings.NewReader("y")); err == nil {
		t.Error("cancelled save succeeded")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".partial*")); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestS3(t *testing.T) {
	var mu sync.Mutex
	objects := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[r.URL.Path] = string(b)
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
				return
			}
			_, _ = io.WriteString(w, b)
		case http.MethodDelete:
			delete(objects, r.URL.Path)
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	check(t, storage.NewS3(s3.New(s3.Options{BaseEndpoint: &srv.URL, Region: "x", UsePathStyle: true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		Credentials:                credentials.NewStaticCredentialsProvider("a", "b", "")}), "bucket"))
}
