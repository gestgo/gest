package echo_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/echo"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type nameDTO struct {
	Name string `json:"name" validate:"required"`
}

func do(t testing.TB, method, url, role, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Role", role)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(b))
}

func TestConformance(t *testing.T) {
	s := echo.New(echo.Config{Host: "127.0.0.1"})
	gesttest.TestTransport(t, gesttest.Conformance{
		Modules: []*gest.Module{gest.NewModule("http", gest.Transports(func() *echo.Server { return s }))},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return gest.Post("/hello", func(ctx context.Context, in nameDTO) (string, error) { return h(ctx, in.Name) })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			status, body := do(t, "POST", fmt.Sprintf("http://%s/hello", s.Addr()), role, fmt.Sprintf(`{"name":%q}`, name))
			if status == http.StatusCreated {
				var reply string
				_ = json.Unmarshal([]byte(body), &reply)
				return reply, ""
			}
			if strings.Contains(body, "hunter2") {
				t.Error("internal error leaked")
			}
			var e echo.ErrorBody
			_ = json.Unmarshal([]byte(body), &e)
			if e.StatusCode != status {
				t.Errorf("body %s with status %d", body, status)
			}
			return "", e.Code
		},
	})
}

type updateDTO struct {
	ID    string `param:"id" json:"id"`
	Page  int    `query:"page"`
	Trace string `header:"X-Trace"`
	Name  string `json:"name"`
}
type controller struct {
	gest.Controller `path:"/users"`
}

func (*controller) Update() gest.Route {
	return gest.Put("/{id}", func(_ context.Context, in updateDTO) (updateDTO, error) { return in, nil })
}
func (*controller) Remove() gest.Route {
	return gest.Delete("/{id}", func(context.Context, updateDTO) (gest.Empty, error) { return gest.Empty{}, nil })
}
func (*controller) Accept() gest.Route {
	return gest.Post("", func(context.Context, updateDTO) (*updateDTO, error) { return &updateDTO{}, nil }).With(gest.Status(202))
}
func (*controller) Raw() gest.Route {
	return gest.Get("/raw", func(ctx context.Context, _ gest.Empty) (gest.Empty, error) {
		c, _ := echo.RawContext(ctx)
		return gest.Empty{}, c.String(200, "raw")
	})
}

func TestRequestsAndResponses(t *testing.T) {
	s := echo.New(echo.Config{Host: "127.0.0.1", Prefix: "/api", BodyLimit: "1K",
		Handlers: map[string]http.Handler{"/plain": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "plain") })}})
	gesttest.Start(t, gest.NewModule("m",
		gest.Transports(func() *echo.Server { return s }),
		gest.Controllers(func() *controller { return &controller{} })), quiet)
	base := "http://" + s.Addr().String()
	for _, tc := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"PUT", "/api/users/7?page=2", `{"id":"999","name":"An"}`, 200, `{"id":"7","Page":2,"Trace":"","name":"An"}`},
		{"PUT", "/api/users/7?page=x", `{}`, 400, `{"statusCode":400,"code":"bad_input","message":"malformed request"}`},
		{"PUT", "/api/users/7", `{`, 400, `{"statusCode":400,"code":"bad_input","message":"malformed request"}`},
		{"PUT", "/api/users/7", `{"name":"` + strings.Repeat("x", 2000) + `"}`, 413, `{"statusCode":413,"message":"Request Entity Too Large"}`},
		{"DELETE", "/api/users/7", "", 204, ""},
		{"POST", "/api/users", `{}`, 202, `{"id":"","Page":0,"Trace":"","name":""}`},
		{"GET", "/api/users/raw", "", 200, "raw"},
		{"GET", "/plain", "", 200, "plain"},
		{"GET", "/nope", "", 404, `{"statusCode":404,"message":"Not Found"}`},
	} {
		status, body := do(t, tc.method, base+tc.path, "", tc.body)
		if status != tc.status || body != tc.want {
			t.Errorf("%s %s = %d %s", tc.method, tc.path, status, body)
		}
	}
}

func TestPortInUseFailsStart(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	app := gest.New(gest.NewModule("m",
		gest.Imports(echo.Module(echo.Config{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port})),
		gest.Controllers(func() *controller { return &controller{} })), quiet)
	if err := app.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("err = %v", err)
	}
}
