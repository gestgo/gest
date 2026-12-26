package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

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

// TestS3Server runs against a real server, such as RustFS or MinIO.
func TestS3Server(t *testing.T) {
	endpoint := os.Getenv("GEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set GEST_S3_ENDPOINT to run, for example http://localhost:9000 with the credentials minioadmin and minioadmin")
	}
	ctx := context.Background()
	client := s3.New(s3.Options{BaseEndpoint: &endpoint, Region: "us-east-1", UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider("minioadmin", "minioadmin", "")})
	bucket := fmt.Sprintf("gest-%d", time.Now().UnixNano())
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: &bucket}) })
	s := storage.NewS3(client, bucket)
	check(t, s)

	large := bytes.Repeat([]byte("0123456789abcdef"), 20<<20/16) // uploaded in parts
	for name, body := range map[string][]byte{"large.bin": large, "empty": nil, "hồ sơ/a b+c%2F#?.txt": []byte("x")} {
		// A reader that is only a reader, like the body of a request.
		if err := s.Save(ctx, name, io.MultiReader(bytes.NewReader(body))); err != nil {
			t.Errorf("save %s: %v", name, err)
			continue
		}
		r, err := s.Open(ctx, name)
		if err != nil {
			t.Errorf("open %s: %v", name, err)
			continue
		}
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, body) {
			t.Errorf("%s: read %d bytes, want %d: %v", name, len(got), len(body), err)
		}
		r.Close()
		if err := s.Delete(ctx, name); err != nil {
			t.Error(err)
		}
	}

	// A failed upload leaves nothing behind.
	broken := io.MultiReader(bytes.NewReader(large), iotest.ErrReader(errors.New("connection lost")))
	if err := s.Save(ctx, "broken", broken); err == nil {
		t.Error("a broken upload succeeded")
	}
	if _, err := s.Open(ctx, "broken"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("open after a broken upload: %v", err)
	}
	parts, err := client.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: &bucket, Prefix: aws.String("broken")})
	if err != nil || len(parts.Uploads) != 0 {
		t.Errorf("unfinished uploads = %v, %v", parts, err)
	}
	if _, err := storage.NewS3(client, bucket+"-missing").Open(ctx, "x"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing bucket looks like a missing file: %v", err)
	}
}
