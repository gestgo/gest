package graphql_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/graphql"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

func post(url string, header map[string]string, query string, vars any) (int, string, error) {
	b, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req, _ := http.NewRequest("POST", url, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	return res.StatusCode, string(out), err
}

type nameDTO struct {
	Name string `json:"name" validate:"required"`
}

func TestConformance(t *testing.T) {
	s := graphql.New(graphql.Config{Host: "127.0.0.1"})
	gesttest.TestTransport(t, gesttest.Conformance{
		Modules: []*gest.Module{gest.NewModule("graphql", gest.Transports(func() *graphql.Server { return s }))},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return graphql.Query("hello", func(ctx context.Context, in nameDTO) (string, error) { return h(ctx, in.Name) })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			_, body, err := post(fmt.Sprintf("http://%s/graphql", s.Addr()), map[string]string{"X-Role": role},
				`query($n: String!) { hello(name: $n) }`, map[string]any{"n": name})
			if err != nil {
				t.Error(err)
				return "", ""
			}
			if strings.Contains(body, "hunter2") {
				t.Error("internal error leaked")
			}
			var res struct {
				Data   struct{ Hello string }
				Errors []struct{ Extensions struct{ Code gest.Code } }
			}
			if err := json.Unmarshal([]byte(body), &res); err != nil {
				t.Errorf("%s: %v", body, err)
			}
			if len(res.Errors) > 0 {
				return "", res.Errors[0].Extensions.Code
			}
			return res.Data.Hello, ""
		},
	})
}

type role string

type User struct {
	ID      string         `json:"id" graphql:"ID"`
	Name    string         `json:"name" doc:"Full name"`
	Role    role           `json:"role"`
	Joined  time.Time      `json:"joined"`
	Boss    *User          `json:"boss"`
	Tags    []string       `json:"tags"`
	Views   int64          `json:"views"`
	Score   float64        `json:"score"`
	Avatar  []byte         `json:"avatar"`
	Extra   map[string]any `json:"extra"`
	Secret  string         `json:"-"`
	Private string         `json:"private" graphql:"-"`
}

type Post struct {
	Title string `json:"title"`
}

type filterDTO struct {
	Roles []role     `json:"roles"`
	Since *time.Time `json:"since"`
	Min   int64      `json:"min"`
	Deep  *filterDTO `json:"deep"`
}

type resolver struct{ gest.Controller }

func (*resolver) User() gest.Route {
	return graphql.Query("user", func(_ context.Context, in struct {
		ID string `json:"id" graphql:"ID" validate:"required"`
	}) (*User, error) {
		if in.ID == "0" {
			return nil, nil
		}
		return &User{ID: in.ID, Name: "An", Role: "admin", Joined: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Boss: &User{ID: "9"},
			Views: math.MaxInt64, Score: 1.5, Avatar: []byte("hi"), Extra: map[string]any{"k": 1}, Secret: "s", Private: "p"}, nil
	}).With(graphql.Description("Finds a user"))
}

func (*resolver) Echo() gest.Route {
	return graphql.Query("echo", func(_ context.Context, in struct {
		Filter filterDTO `json:"filter"`
		Limit  int       `json:"limit" validate:"max=10"`
	}) (string, error) {
		since := ""
		if in.Filter.Since != nil {
			since = in.Filter.Since.Format(time.DateOnly)
		}
		return fmt.Sprint(in.Filter.Roles, since, in.Filter.Min, in.Filter.Deep != nil, in.Limit), nil
	})
}

func (*resolver) Rename() gest.Route {
	return graphql.Mutation("ping", func(context.Context, gest.Empty) (gest.Empty, error) { return gest.Empty{}, nil })
}

func (*resolver) Posts() gest.Route {
	return graphql.Field("posts", func(_ context.Context, u *User, in struct {
		First int `json:"first"`
	}) ([]Post, error) {
		if u.ID == "9" {
			return nil, gest.Forbidden("not yours")
		}
		return []Post{{Title: fmt.Sprintf("%s-%d", u.ID, in.First)}}, nil
	})
}

func start(t *testing.T, cfg graphql.Config, ctor any) *httptest.Server {
	t.Helper()
	cfg.NoListen = true
	s := graphql.New(cfg)
	gesttest.Start(t, gest.NewModule("m", gest.Transports(func() *graphql.Server { return s }), gest.Controllers(ctor)), quiet)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return srv
}

func TestQueries(t *testing.T) {
	srv := start(t, graphql.Config{MaxDepth: 5, MaxFields: 200}, func() *resolver { return &resolver{} })
	// Each fragment doubles the one before it.
	bomb := `{user(id:1){...f0}} fragment f12 on User{id}`
	for i := range 12 {
		bomb += fmt.Sprintf(" fragment f%d on User{...f%d ...f%d}", i, i+1, i+1)
	}
	for _, tc := range []struct {
		query  string
		vars   any
		status int
		want   string
	}{
		{`{user(id:"1"){id name role joined boss{id boss{id}} tags views score avatar extra}}`, nil, 200,
			`{"data":{"user":{"avatar":"aGk=","boss":{"boss":null,"id":"9"},"extra":{"k":1},"id":"1","joined":"2026-01-02T03:04:05Z","name":"An","role":"admin","score":1.5,"tags":[],"views":"9223372036854775807"}}}`},
		{`{user(id:"0"){id}}`, nil, 200, `{"data":{"user":null}}`},
		{`{user(id:"1"){posts(first:2){title}}}`, nil, 200, `{"data":{"user":{"posts":[{"title":"1-2"}]}}}`},
		{`mutation{ping}`, nil, 200, `{"data":{"ping":true}}`},
		{`query($f:FilterInput){echo(filter:$f,limit:3)}`, map[string]any{"f": map[string]any{"roles": []string{"a"}, "since": "2026-05-06T00:00:00Z", "min": "9223372036854775807", "deep": map[string]any{}}}, 200,
			`{"data":{"echo":"[a]2026-05-069223372036854775807 true 3"}}`},
		{`{echo(filter:{min:5,roles:["x"]})}`, nil, 200, `{"data":{"echo":"[x]5 false 0"}}`},
		{`{echo(limit:11)}`, nil, 200, `"code":"bad_input"`},
		{`{user(id:"1"){name boss{posts{title}}}}`, nil, 200, `"message":"not yours"`},
		{`{user(id:"1"){secret}}`, nil, 400, `Cannot query field`},
		{`{user(id:"1"){private}}`, nil, 400, `Cannot query field`},
		{`{user{id}}`, nil, 400, `argument \"id\"`},
		{`{user(`, nil, 400, `Syntax Error`},
		{``, nil, 400, `errors`},
		{`{user(id:1){boss{boss{boss{boss{id}}}}}}`, nil, 400, `deeper than 5`},
		{bomb, nil, 400, `more than 200 fields`},
		{`{user(id:1){` + strings.Repeat("id ", 9000) + `}}`, nil, 400, `more than 200 fields`},
		{`{__schema{types{fields{type{ofType{ofType{ofType{ofType{name}}}}}}}}}`, nil, 200, `"ofType"`},
		{`{__type(name:"User"){fields{name description}}}`, nil, 200, `"description":"Full name"`},
		{strings.Repeat(" ", 40<<10), nil, 413, `too long`},
	} {
		status, body, err := post(srv.URL, nil, tc.query, tc.vars)
		if err != nil || status != tc.status || !strings.Contains(body, tc.want) {
			t.Errorf("%.90s\n got %d %.400s %v\nwant %d %s", tc.query, status, body, err, tc.status, tc.want)
		}
	}
	res, err := http.Post(srv.URL, "text/plain", strings.NewReader(`{"query":"{user(id:1){id}}"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("plain text = %d", res.StatusCode)
	}
}

func TestNoIntrospection(t *testing.T) {
	srv := start(t, graphql.Config{NoIntrospection: true}, func() *resolver { return &resolver{} })
	for _, q := range []string{`{__schema{types{name}}}`, `{...f} fragment f on Query{__type(name:"User"){name}}`} {
		if status, body, _ := post(srv.URL, nil, q, nil); status != 400 || !strings.Contains(body, "disabled") {
			t.Errorf("%s = %d %s", q, status, body)
		}
	}
	if _, body, _ := post(srv.URL, nil, `{user(id:1){__typename}}`, nil); !strings.Contains(body, `"User"`) {
		t.Errorf("typename = %s", body)
	}
}

type single struct {
	gest.Controller
	r gest.Route
}

func (s *single) Route() gest.Route { return s.r }

func TestMistakesStopTheApplication(t *testing.T) {
	type unnamed = struct {
		A struct{ B int } `json:"a"`
	}
	for want, r := range map[string]gest.Route{
		"at least one graphql.Query": graphql.Mutation("x", func(context.Context, gest.Empty) (int, error) { return 0, nil }),
		"must be a struct":           graphql.Query("x", func(context.Context, string) (int, error) { return 0, nil }),
		"not a GraphQL name":         graphql.Query("x-y", func(context.Context, gest.Empty) (int, error) { return 0, nil }),
		"cannot represent":           graphql.Query("x", func(context.Context, gest.Empty) (chan int, error) { return nil, nil }),
		"a name":                     graphql.Query("x", func(context.Context, gest.Empty) (unnamed, error) { return unnamed{}, nil }),
		"no query or mutation":       graphql.Field("x", func(context.Context, *Post, gest.Empty) (int, error) { return 0, nil }),
	} {
		err := gest.New(gest.NewModule("m", gest.Imports(graphql.Module(graphql.Config{NoListen: true})), gest.Controllers(func() *single { return &single{r: r} })), quiet).Err()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
