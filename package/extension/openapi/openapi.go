// Package openapi describes the HTTP routes of an application as an OpenAPI
// 3.1 document and serves it with Swagger UI.
//
// Everything is derived from the routes: paths, inputs, outputs and the rules
// in `validate` tags. Struct fields may add `doc:"..."` and `example:"..."`.
package openapi

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
)

// Config describes the API.
type Config struct {
	Title       string
	Version     string
	Description string
	// BasePath is the public path in front of all routes. By default it is
	// found from the URL of the document; set it when a proxy strips a prefix.
	BasePath string
	// Security names the ways to authenticate; see Bearer and APIKey. Routes
	// refer to them with Secure.
	Security map[string]SecurityScheme
	// NoUI serves only the document and not Swagger UI, which loads its scripts
	// from unpkg.com.
	NoUI bool
}

// SecurityScheme is an OpenAPI security scheme.
type SecurityScheme map[string]any

// Bearer is authentication with "Authorization: Bearer <token>".
func Bearer() SecurityScheme { return SecurityScheme{"type": "http", "scheme": "bearer"} }

// APIKey is authentication with a header.
func APIKey(header string) SecurityScheme {
	return SecurityScheme{"type": "apiKey", "in": "header", "name": header}
}

type (
	summaryKey     struct{}
	descriptionKey struct{}
	tagsKey        struct{}
	secureKey      struct{}
	hiddenKey      struct{}
)

// Summary sets the one-line summary of a route. The default is its method name.
func Summary(s string) gest.Option { return gest.Meta(summaryKey{}, s) }

// Description sets the longer description of a route.
func Description(s string) gest.Option { return gest.Meta(descriptionKey{}, s) }

// Tags groups a route. The default is the controller's name.
func Tags(tags ...string) gest.Option { return gest.Meta(tagsKey{}, tags) }

// Secure documents that a route needs one of the named security schemes. It
// checks nothing itself: use a guard for that.
func Secure(schemes ...string) gest.Option { return gest.Meta(secureKey{}, schemes) }

// Hidden leaves a route out of the document.
func Hidden() gest.Option { return gest.Meta(hiddenKey{}, true) }

// Module serves GET /openapi.json and, unless disabled, GET /docs.
func Module(cfg Config) *gest.Module {
	return gest.NewModule("openapi", gest.Providers(gest.Value(cfg)), gest.Controllers(newController))
}

type object = map[string]any

// Document is an OpenAPI document, ready to be encoded as JSON.
type Document map[string]any

type controller struct {
	gest.Controller
	cfg Config
	doc Document
}

func newController(lc fx.Lifecycle, rt *gest.Runtime, cfg Config) *controller {
	c := &controller{cfg: cfg}
	lc.Append(fx.StartHook(func() (err error) {
		c.doc, err = Generate(cfg, rt.Routes())
		return err
	}))
	return c
}

// rawRequest is implemented by echo.Context.
type rawRequest interface {
	Request() *http.Request
	HTML(code int, html string) error
}

func raw(ctx context.Context) (rawRequest, bool) {
	ec, ok := gest.FromContext(ctx)
	if !ok {
		return nil, false
	}
	r, ok := ec.Raw().(rawRequest)
	return r, ok
}

const documentPath = "/openapi.json"

func (c *controller) Document() gest.Route {
	return gest.Get(documentPath, func(ctx context.Context, _ gest.Empty) (Document, error) {
		base := c.cfg.BasePath
		if r, ok := raw(ctx); ok && base == "" {
			base = strings.TrimSuffix(r.Request().URL.Path, documentPath)
		}
		if base == "" {
			base = "/"
		}
		doc := Document{"servers": []object{{"url": base}}}
		for k, v := range c.doc {
			doc[k] = v
		}
		return doc, nil
	}).With(Hidden())
}

// The page finds the document next to itself, whatever the prefix.
var page = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.}}</title>
<link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5.36.0/swagger-ui.css" integrity="sha384-z/AtSaOHGn5MJ5auAHXUypohywlIWLBZo1jeGmhdpVIbCnFhxAH92cwdV41oyINc" crossorigin="anonymous">
</head>
<body>
<div id="ui"></div>
<script src="https://unpkg.com/swagger-ui-dist@5.36.0/swagger-ui-bundle.js" integrity="sha384-fUpRgC19yPykTqzdrUbdAg8NTiu16NEKf9U12J+IJWCg8/1mEI8f2+PEIz60Wyd+" crossorigin="anonymous"></script>
<script>SwaggerUIBundle({url: "openapi.json", dom_id: "#ui"})</script>
</body>
</html>
`))

func (c *controller) UI() gest.Route {
	return gest.Get("/docs", func(ctx context.Context, _ gest.Empty) (gest.Empty, error) {
		r, ok := raw(ctx)
		if !ok || c.cfg.NoUI {
			return gest.Empty{}, gest.NotFound("not found")
		}
		var b strings.Builder
		if err := page.Execute(&b, c.cfg.Title); err != nil {
			return gest.Empty{}, err
		}
		return gest.Empty{}, r.HTML(http.StatusOK, b.String())
	}).With(Hidden())
}

var param = regexp.MustCompile(`\{([^{}/]+)\}`)

// Generate builds the document without a running application, for example to
// write it to a file with App.Routes.
func Generate(cfg Config, routes []*gest.Route) (Document, error) {
	g := &generator{schemas: object{}, names: map[component]string{}}
	paths := map[string]object{}
	for _, r := range routes {
		if r.Kind() != gest.KindHTTP || r.Value(hiddenKey{}) != nil {
			continue
		}
		op, err := g.operation(cfg, r)
		if err != nil {
			return nil, err
		}
		path := r.Pattern()
		if path == "" {
			path = "/"
		}
		if paths[path] == nil {
			paths[path] = object{}
		}
		paths[path][strings.ToLower(r.Method())] = op
	}
	info := object{"title": cfg.Title, "version": cfg.Version}
	if cfg.Description != "" {
		info["description"] = cfg.Description
	}
	g.schemas["Error"] = object{"type": "object", "required": []string{"statusCode", "message"}, "properties": object{
		"statusCode": object{"type": "integer"},
		"code":       object{"type": "string"},
		"message":    object{"type": "string"},
		"details":    object{},
	}}
	components := object{"schemas": g.schemas}
	if len(cfg.Security) > 0 {
		components["securitySchemes"] = cfg.Security
	}
	return Document{"openapi": "3.1.0", "info": info, "paths": paths, "components": components}, nil
}

func (g *generator) operation(cfg Config, r *gest.Route) (object, error) {
	owner, method, _ := strings.Cut(r.Name(), ".")
	op := object{"operationId": strings.ReplaceAll(r.Name(), ".", "_"), "summary": method}
	if s, ok := r.Value(summaryKey{}).(string); ok {
		op["summary"] = s
	}
	if s, ok := r.Value(descriptionKey{}).(string); ok {
		op["description"] = s
	}
	tags, ok := r.Value(tagsKey{}).([]string)
	if !ok {
		tag := strings.TrimSuffix(owner, "Controller")
		if tag == "" { // the type is just called Controller
			tag = "default"
		}
		tags = []string{tag}
	}
	op["tags"] = tags
	if names, ok := r.Value(secureKey{}).([]string); ok {
		var security []object
		for _, n := range names {
			if _, ok := cfg.Security[n]; !ok {
				return nil, fmt.Errorf("openapi: %s uses security scheme %q, which is not in Config.Security", r.Name(), n)
			}
			security = append(security, object{n: []string{}})
		}
		op["security"] = security
	}

	params, body, required := g.input(r)
	seen := map[string]bool{}
	for _, p := range params {
		if p["in"] == "path" {
			seen[p["name"].(string)] = true
		}
	}
	for _, m := range param.FindAllStringSubmatch(r.Pattern(), -1) {
		if !seen[m[1]] {
			params = append(params, object{"name": m[1], "in": "path", "required": true, "schema": object{"type": "string"}})
		}
	}
	if len(params) > 0 {
		op["parameters"] = params
	}
	if body != nil {
		op["requestBody"] = object{"required": required, "content": content(body)}
	}

	status := r.SuccessStatus()
	response := object{"description": "Success"}
	if r.Out() == emptyType {
		if status == 0 {
			status = http.StatusNoContent
		}
	} else {
		response["content"] = content(g.schema(r.Out(), false))
	}
	if status == 0 {
		status = http.StatusOK
		if r.Method() == http.MethodPost {
			status = http.StatusCreated
		}
	}
	op["responses"] = object{
		strconv.Itoa(status): response,
		"default":            object{"description": "Error", "content": content(ref("Error"))},
	}
	return op, nil
}

func content(schema object) object { return object{"application/json": object{"schema": schema}} }
func ref(name string) object       { return object{"$ref": "#/components/schemas/" + name} }
