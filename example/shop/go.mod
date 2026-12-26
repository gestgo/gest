module shop

go 1.26.0

require (
	github.com/coder/websocket v1.8.17
	github.com/gestgo/gest/package/core/gest v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/echo v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/event v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/graphql v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/mcp v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/openapi v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/schedule v0.1.0-rc.2
	github.com/gestgo/gest/package/extension/ws v0.1.0-rc.2
	github.com/gestgo/gest/package/technique/health v0.1.0-rc.2
	github.com/mark3labs/mcp-go v1.10.0
	go.uber.org/fx v1.24.0
)

require (
	github.com/gabriel-vasile/mimetype v1.4.16 // indirect
	github.com/go-playground/locales v0.14.2 // indirect
	github.com/go-playground/universal-translator v0.18.2 // indirect
	github.com/go-playground/validator/v10 v10.30.6 // indirect
	github.com/google/jsonschema-go v0.4.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/graphql-go/graphql v0.8.1 // indirect
	github.com/labstack/echo/v4 v4.16.6 // indirect
	github.com/labstack/gommon v0.5.0 // indirect
	github.com/leodido/go-urn v1.5.0 // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.22 // indirect
	github.com/robfig/cron/v3 v3.0.1 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2 // indirect
	github.com/spf13/cast v1.7.1 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	github.com/valyala/fasttemplate v1.2.2 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.uber.org/dig v1.19.0 // indirect
	go.uber.org/multierr v1.10.0 // indirect
	go.uber.org/zap v1.26.0 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.15.0 // indirect
)

replace (
	github.com/gestgo/gest/package/core/gest => ../../package/core/gest
	github.com/gestgo/gest/package/extension/echo => ../../package/extension/echo
	github.com/gestgo/gest/package/extension/event => ../../package/extension/event
	github.com/gestgo/gest/package/extension/graphql => ../../package/extension/graphql
	github.com/gestgo/gest/package/extension/mcp => ../../package/extension/mcp
	github.com/gestgo/gest/package/extension/openapi => ../../package/extension/openapi
	github.com/gestgo/gest/package/extension/schedule => ../../package/extension/schedule
	github.com/gestgo/gest/package/extension/ws => ../../package/extension/ws
	github.com/gestgo/gest/package/technique/health => ../../package/technique/health
)
