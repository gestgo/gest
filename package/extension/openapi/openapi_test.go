package openapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/pb33f/libopenapi/datamodel"
	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/echo"
	"github.com/gestgo/gest/package/extension/openapi"
)

type audit struct {
	CreatedAt time.Time `json:"createdAt"`
}

type User struct {
	audit
	ID      string          `json:"id"`
	Role    string          `json:"role,omitempty"`
	Friends []*User         `json:"friends"`
	Labels  map[string]int  `json:"labels,omitempty"`
	Secret  string          `json:"-"`
	Extra   json.RawMessage `json:"extra,omitempty"`
	Avatar  []byte          `json:"avatar,omitempty"`
	Boss    *User           `json:"boss"`
	Score   *int            `json:"score"`
}

type Page[T any] struct {
	Items []T `json:"items"`
}

type createDTO struct {
	Name  string   `json:"name" validate:"required,min=2,max=50" doc:"Full name" example:"An"`
	Email string   `json:"email" validate:"omitempty,email"`
	Role  string   `json:"role" validate:"omitempty,oneof=admin user"`
	Age   int      `json:"age" validate:"gte=0,lt=150"`
	Tags  []string `json:"tags" validate:"max=3,dive,min=1"`
}

type updateDTO struct {
	ID   string `param:"id" json:"-" validate:"required"`
	Name string `json:"name" validate:"required"`
}

type listDTO struct {
	Limit int    `query:"limit" validate:"min=1,max=100"`
	Lang  string `header:"Accept-Language"`
}

type userController struct {
	gest.Controller `path:"/users"`
	secure          string
}

func (c *userController) Create() gest.Route {
	return gest.Post("", func(context.Context, createDTO) (*User, error) { return &User{ID: "1"}, nil }).
		With(openapi.Summary("Adds a user"), openapi.Secure(c.secure))
}
func (c *userController) List() gest.Route {
	return gest.Get("", func(context.Context, listDTO) (Page[User], error) { return Page[User]{}, nil })
}
func (c *userController) Update() gest.Route {
	return gest.Put("/{id}", func(context.Context, updateDTO) (User, error) { return User{}, nil })
}
func (c *userController) Remove() gest.Route {
	return gest.Delete("/{id}", func(context.Context, gest.Empty) (gest.Empty, error) { return gest.Empty{}, nil })
}

// Echo returns its input, so User is both an input and an output.
func (c *userController) Echo() gest.Route {
	return gest.Post("/echo", func(_ context.Context, u User) (User, error) { return u, nil }).With(gest.Status(200))
}

func start(t *testing.T, secure string) (*echo.Server, error) {
	t.Helper()
	var srv *echo.Server
	app := gest.New(gest.NewModule("app", gest.Imports(
		echo.Module(echo.Config{Host: "127.0.0.1", Prefix: "/api"}),
		openapi.Module(openapi.Config{Title: "T <x>", Version: "1", Security: map[string]openapi.SecurityScheme{"bearer": openapi.Bearer()}}),
	), gest.Controllers(func() *userController { return &userController{secure: secure} })),
		gest.WithFx(fx.Populate(&srv)), gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err := app.Start(context.Background()); err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	return srv, nil
}

func get(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if w.Code != 200 {
		t.Fatalf("%s = %d %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

func TestDocument(t *testing.T) {
	srv, err := start(t, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	body := get(t, srv, "/api/openapi.json")

	// An independent implementation must accept it.
	doc, err := libopenapi.NewDocumentWithConfiguration([]byte(body), &datamodel.DocumentConfiguration{
		IgnoreArrayCircularReferences:       true, // User.friends is a list of users, which may be empty
		IgnorePolymorphicCircularReferences: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	v, errs := validator.NewValidator(doc)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if ok, problems := v.ValidateDocument(); !ok {
		for _, p := range problems {
			t.Errorf("%s: %s %v", p.Message, p.Reason, p.SchemaValidationErrors)
		}
	}

	var root any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		t.Fatal(err)
	}
	at := func(path string) any {
		v := root
		for _, k := range strings.Split(path, " ") {
			switch x := v.(type) {
			case map[string]any:
				v = x[k]
			case []any:
				v = x[k[0]-'0']
			default:
				return nil
			}
		}
		return v
	}
	for path, want := range map[string]string{
		"servers 0 url":              `"/api"`,
		"paths /users post summary":  `"Adds a user"`,
		"paths /users post tags":     `["user"]`,
		"paths /users post security": `[{"bearer":[]}]`,
		"paths /users post responses 201 content application/json schema":    `{"$ref":"#/components/schemas/User"}`,
		"paths /users post requestBody content application/json schema":      `{"$ref":"#/components/schemas/createDTO"}`,
		"paths /users get requestBody":                                       `null`,
		"paths /users get parameters":                                        `[{"in":"query","name":"limit","schema":{"maximum":100,"minimum":1,"type":"integer"}},{"in":"header","name":"Accept-Language","schema":{"type":"string"}}]`,
		"paths /users get responses 200 content application/json schema":     `{"$ref":"#/components/schemas/Page_openapi_test.User"}`,
		"paths /users/{id} put parameters":                                   `[{"in":"path","name":"id","required":true,"schema":{"type":"string"}}]`,
		"paths /users/{id} put requestBody content application/json schema":  `{"properties":{"name":{"type":"string"}},"required":["name"],"type":"object"}`,
		"paths /users/{id} delete parameters":                                `[{"in":"path","name":"id","required":true,"schema":{"type":"string"}}]`,
		"paths /users/{id} delete responses 204":                             `{"description":"Success"}`,
		"paths /users/echo post requestBody content application/json schema": `{"$ref":"#/components/schemas/UserInput"}`,
		"paths /openapi.json":                                                `null`,
		"components schemas createDTO required":                              `["name"]`,
		"components schemas createDTO properties name":                       `{"description":"Full name","examples":["An"],"maxLength":50,"minLength":2,"type":"string"}`,
		"components schemas createDTO properties email":                      `{"format":"email","type":"string"}`,
		"components schemas createDTO properties role":                       `{"enum":["admin","user"],"type":"string"}`,
		"components schemas createDTO properties age":                        `{"exclusiveMaximum":150,"minimum":0,"type":"integer"}`,
		"components schemas createDTO properties tags":                       `{"items":{"minLength":1,"type":"string"},"maxItems":3,"type":"array"}`,
		"components schemas User required":                                   `["createdAt","id","friends","boss","score"]`,
		"components schemas User properties":                                 `{"avatar":{"contentEncoding":"base64","type":"string"},"boss":{"anyOf":[{"$ref":"#/components/schemas/User"},{"type":"null"}]},"createdAt":{"format":"date-time","type":"string"},"extra":{},"friends":{"items":{"$ref":"#/components/schemas/User"},"type":"array"},"id":{"type":"string"},"labels":{"additionalProperties":{"type":"integer"},"type":"object"},"role":{"type":"string"},"score":{"type":["integer","null"]}}`,
	} {
		var w any
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			t.Fatal(err)
		}
		if got := at(path); !reflect.DeepEqual(got, w) {
			b, _ := json.Marshal(got)
			t.Errorf("%s\n got %s\nwant %s", path, b, want)
		}
	}

	if ui := get(t, srv, "/api/docs"); !strings.Contains(ui, "<title>T &lt;x&gt;</title>") {
		t.Errorf("page = %s", ui)
	}
}

type Controller struct{ gest.Controller }

func (*Controller) Root() gest.Route {
	return gest.Get("/", func(context.Context, gest.Empty) (string, error) { return "", nil })
}

func TestPlainControllerName(t *testing.T) {
	app := gest.New(gest.NewModule("m", gest.Imports(echo.Module(echo.Config{})), gest.Controllers(func() *Controller { return &Controller{} })))
	doc, err := openapi.Generate(openapi.Config{}, app.Routes())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(doc); !strings.Contains(string(b), `"tags":["default"]`) {
		t.Errorf("document = %s", b)
	}
}

func TestUnknownSchemeStopsTheApplication(t *testing.T) {
	if _, err := start(t, "typo"); err == nil || !strings.Contains(err.Error(), `security scheme "typo"`) {
		t.Errorf("err = %v", err)
	}
}
