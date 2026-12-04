// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package plughttp serves Plug methods and schema documentation over HTTP.
package plughttp

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugimpl"
)

// Options configures the handler returned by [New].
type Options struct {
	// Authenticate identifies the caller.
	// Nil uses the request's context.
	Authenticate func(*http.Request) (plug.Principal, error)

	// MaxBodyBytes limits JSON request bodies.
	// Zero uses the server's MaxFrameSize; negative values are invalid.
	MaxBodyBytes int64
}

// Binding maps a Plug method to an HTTP method and path.
type Binding = plug.HTTPBinding

// Route serves an HTTP binding.
type Route struct {
	server  *plug.Server
	binding Binding
	method  plug.Method
	handler func(http.ResponseWriter, *http.Request, int64)
}

type routeFields struct {
	known map[string]bool
	path  []bool
}

func compileRouteFields(method plug.Method, binding Binding) routeFields {
	known := make(map[string]bool, len(method.Fields))
	path := make([]bool, len(method.Fields))
	for i, field := range method.Fields {
		known[field.Name] = true
		path[i] = strings.Contains(binding.Path, "{"+field.Name+"}") || strings.Contains(binding.Path, "{"+field.Name+"...}")
	}
	return routeFields{known: known, path: path}
}

// NewRoute returns a route for method and binding.
// decode fills a request from validated fields.
// It is required when the method has fields.
func NewRoute[Request, Response any](
	server *plug.Server,
	rpc plugimpl.RPC[Request, Response],
	binding Binding,
	decode func(map[string]jsontext.Value, *Request) error,
) Route {
	info := rpc.Method()
	if len(info.Fields) > 0 && decode == nil {
		return Route{
			server:  server,
			binding: binding,
			method:  info,
		}
	}

	compiled := compileRouteFields(info, binding)
	return Route{
		server:  server,
		binding: binding,
		method:  info,
		handler: func(w http.ResponseWriter, r *http.Request, maxBody int64) {
			fields, err := readFields(r, rpc.Schema(), info, binding, compiled, maxBody)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err, nil)
				return
			}

			var value Request
			if decode != nil {
				if err := decode(fields, &value); err != nil {
					writeError(w, http.StatusBadRequest, "bad_request", err, nil)
					return
				}
			}

			response, err := server.Invoke(r.Context(), rpc, value)
			if err != nil {
				writeMethodError(w, rpc, err)
				return
			}
			if _, ok := any(response).(plugimpl.Void); ok {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			buf, err := encodeJSON(response)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal", errors.New("encode response failed"), nil)
				return
			}
			defer putJSONBuffer(buf)
			status, err := responseStatus(response)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal", err, nil)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			if status != http.StatusOK {
				w.WriteHeader(status)
			}
			w.Write(buf.data.Bytes())
		},
	}
}

func responseStatus(response any) (int, error) {
	status := http.StatusOK
	if value, ok := response.(interface{ HTTPStatus() int }); ok {
		status = value.HTTPStatus()
	}
	if status < 200 || status > 599 {
		return 0, fmt.Errorf("invalid HTTP response status %d", status)
	}
	return status, nil
}

// New seals server and returns an HTTP handler for routes.
// Routes must belong to server and match its schema.
// Invalid or conflicting HTTP patterns return an error.
//
// Non-void responses with an HTTPStatus() int method select the response status.
// The status must be between 200 and 599.
// Generated clients require a 2xx status that allows a JSON body for a value.
// The default is 200 for a value and 204 for void.
func New(server *plug.Server, routes []Route, opts Options) (http.Handler, error) {
	if opts.MaxBodyBytes < 0 {
		return nil, errors.New("plughttp: MaxBodyBytes cannot be negative")
	}

	if err := server.Seal(); err != nil {
		return nil, err
	}
	if opts.MaxBodyBytes == 0 {
		opts.MaxBodyBytes = int64(server.Limits().MaxFrameSize)
	}

	var (
		schema = server.Schema()
		mux    = http.NewServeMux()
	)
	for _, route := range routes {
		if route.handler == nil {
			return nil, fmt.Errorf("plughttp: route %s %s has no handler", route.binding.Verb, route.binding.Path)
		}
		if route.server != server {
			return nil, fmt.Errorf("plughttp: route %s %s belongs to a different server", route.binding.Verb, route.binding.Path)
		}

		known, ok := plugimpl.LookupMethod(schema, route.method.ID)
		if !ok || known.Name != route.method.Name {
			return nil, fmt.Errorf("plughttp: route method %q is absent from schema", route.method.Name)
		}

		if !slices.Contains(known.HTTP, route.binding) {
			return nil, fmt.Errorf("plughttp: route %s %s is not declared by method %s", route.binding.Verb, route.binding.Path, known.Name)
		}

		pattern := route.binding.Verb + " " + route.binding.Path
		if err := handleRoute(mux, pattern, func(w http.ResponseWriter, r *http.Request) {
			route.handler(w, r, opts.MaxBodyBytes)
		}); err != nil {
			return nil, err
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.Authenticate != nil {
			principal, err := opts.Authenticate(r)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthenticated", err, nil)
				return
			}
			r = r.WithContext(plug.WithPrincipal(r.Context(), principal))
		}

		mux.ServeHTTP(w, r)
	}), nil
}

func handleRoute(mux *http.ServeMux, pattern string, handler http.HandlerFunc) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("plughttp: invalid route %s: %v", pattern, v)
		}
	}()
	mux.HandleFunc(pattern, handler)
	return nil
}

func readFields(r *http.Request, schema *plug.Schema, method plug.Method, binding Binding, compiled routeFields, maxBody int64) (map[string]jsontext.Value, error) {
	if len(method.Fields) == 0 && r.URL.RawQuery == "" && (binding.Verb == http.MethodGet || binding.Verb == http.MethodDelete) {
		return nil, nil
	}

	values := make(map[string]jsontext.Value, len(method.Fields))

	if binding.Verb != http.MethodGet && binding.Verb != http.MethodDelete && r.Body != nil {
		limit := maxBody
		if maxBody < math.MaxInt64 {
			limit = maxBody + 1
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, limit))
		if err != nil {
			return nil, fmt.Errorf("read JSON body: %w", err)
		}

		if int64(len(body)) > maxBody {
			return nil, fmt.Errorf("JSON body exceeds %d bytes", maxBody)
		}

		if len(bytes.TrimSpace(body)) != 0 {
			if err := json.Unmarshal(body, &values); err != nil {
				return nil, fmt.Errorf("decode JSON body: %w", err)
			}
			if values == nil {
				return nil, errors.New("JSON body must be an object")
			}
		}
	}

	var query map[string][]string
	if r.URL.RawQuery != "" {
		query = r.URL.Query()
		for name := range query {
			if !compiled.known[name] {
				return nil, fmt.Errorf("unknown query parameter %q", name)
			}
		}
	}

	for i, field := range method.Fields {
		text, present := query[field.Name]
		if compiled.path[i] {
			text = []string{r.PathValue(field.Name)}
			present = true
		}
		if !present {
			continue
		}
		raw, err := textJSON(schema, field.Type, text)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", field.Name, err)
		}
		values[field.Name] = raw
	}

	if err := validateJSONFields(schema, method.Fields, values, false); err != nil {
		return nil, err
	}

	return values, nil
}

func findType(schema *plug.Schema, name string) *plug.Type {
	for i := range schema.Types {
		if schema.Types[i].Name == name {
			return &schema.Types[i]
		}
	}
	return nil
}

func validateJSONValue(schema *plug.Schema, expr plug.TypeExpr, raw jsontext.Value) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if expr.Optional {
			return nil
		}
		return errors.New("value is required")
	}

	if expr.Kind == plug.TypeExprPrimitive {
		if expr.Name == "time" {
			var t time.Time
			return json.Unmarshal(raw, &t)
		}
		return nil
	}

	if expr.Kind == plug.TypeExprList {
		var values []jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			return err
		}

		if expr.Element != nil {
			for i, value := range values {
				if err := validateJSONValue(schema, *expr.Element, value); err != nil {
					return fmt.Errorf("item %d: %w", i, err)
				}
			}
		}

		return nil
	}

	if expr.Kind == plug.TypeExprMap {
		var values map[string]jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			return err
		}
		for k, value := range values {
			if expr.Key != nil {
				if err := validateMapKey(schema, *expr.Key, k); err != nil {
					return fmt.Errorf("key %q: %w", k, err)
				}
			}
			if expr.Value != nil {
				if err := validateJSONValue(schema, *expr.Value, value); err != nil {
					return fmt.Errorf("key %q: %w", k, err)
				}
			}
		}
		return nil
	}

	typ := findType(schema, expr.Name)
	if typ == nil {
		return nil
	}
	if typ.Kind == plug.TypeNewtype {
		return validateJSONValue(schema, plug.TypeExpr{
			Kind: plug.TypeExprPrimitive,
			Name: typ.Underlying,
		}, raw)
	}

	env := plugimpl.TypeParamEnv(typ, expr.TypeArgs)

	var values map[string]jsontext.Value
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	if typ.Kind == plug.TypeSum {
		var constructorName string
		if tag, ok := values["type"]; ok {
			if err := json.Unmarshal(tag, &constructorName); err != nil {
				return fmt.Errorf("decode %s type: %w", typ.Name, err)
			}
		}
		if constructorName == "" {
			return fmt.Errorf("%s constructor type is required", typ.Name)
		}
		for _, constructor := range typ.Constructors {
			if constructor.Name == constructorName {
				return validateJSONFields(schema, plugimpl.SubstituteFields(constructor.Fields, env), values, true)
			}
		}
		return fmt.Errorf("unknown %s constructor %q", typ.Name, constructorName)
	}

	var fields []plug.Field
	if len(typ.Constructors) == 1 {
		fields = plugimpl.SubstituteFields(typ.Constructors[0].Fields, env)
	}
	return validateJSONFields(schema, fields, values, false)
}

func validateMapKey(schema *plug.Schema, expr plug.TypeExpr, raw string) error {
	name := expr.Name
	if typ := findType(schema, name); typ != nil && typ.Kind == plug.TypeNewtype {
		name = typ.Underlying
	}
	switch name {
	case "i32":
		_, err := strconv.ParseInt(raw, 10, 32)
		return err
	case "i64":
		_, err := strconv.ParseInt(raw, 10, 64)
		return err
	case "u32":
		_, err := strconv.ParseUint(raw, 10, 32)
		return err
	case "u64":
		_, err := strconv.ParseUint(raw, 10, 64)
		return err
	default:
		return nil
	}
}

func validateJSONFields(schema *plug.Schema, fields []plug.Field, values map[string]jsontext.Value, sum bool) error {
	known := make(map[string]bool, len(fields)+1)
	if sum {
		known["type"] = true
	}
	for _, field := range fields {
		known[field.Name] = true
		value, present := values[field.Name]
		if !present {
			if field.Type.Optional {
				continue
			}
			return fmt.Errorf("field %s is required", field.Name)
		}
		if err := validateJSONValue(schema, field.Type, value); err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
	}

	for name := range values {
		if !known[name] {
			return fmt.Errorf("unknown field %q", name)
		}
	}

	return nil
}

func textJSON(schema *plug.Schema, expr plug.TypeExpr, values []string) (jsontext.Value, error) {
	if expr.Kind == plug.TypeExprList {
		elem := plug.TypeExpr{
			Kind: plug.TypeExprPrimitive,
			Name: "string",
		}
		if expr.Element != nil {
			elem = *expr.Element
		}
		items := make([]jsontext.Value, 0, len(values))
		for _, value := range values {
			item, err := scalarJSON(schema, elem, value)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return json.Marshal(items)
	}

	if len(values) > 1 {
		return nil, errors.New("duplicate parameter")
	}
	if len(values) != 1 {
		return nil, errors.New("expected one value")
	}
	return scalarJSON(schema, expr, values[0])
}

func scalarJSON(schema *plug.Schema, expr plug.TypeExpr, value string) (jsontext.Value, error) {
	name := expr.Name
	if typ := findType(schema, name); typ != nil && typ.Kind == plug.TypeNewtype {
		name = typ.Underlying
	}

	switch name {
	case "bool":
		switch value {
		case "true":
			return jsontext.Value("true"), nil
		case "false":
			return jsontext.Value("false"), nil
		default:
			return nil, fmt.Errorf("parse bool %q: expected true or false", value)
		}
	case "i32", "i64":
		v, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse integer %q: %w", value, err)
		}
		return json.Marshal(v)
	case "u32", "u64":
		v, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse integer %q: %w", value, err)
		}
		return json.Marshal(v)
	case "f64":
		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fmt.Errorf("parse float %q: %w", value, err)
		}
		return json.Marshal(v)
	case "bytes":
		data, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, fmt.Errorf("parse bytes %q: %w", value, err)
		}
		return json.Marshal(data)
	case "time":
		t, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return nil, fmt.Errorf("parse time %q: %w", value, err)
		}
		return json.Marshal(t.UTC())
	default:
		return json.Marshal(value)
	}
}

func writeMethodError[Request, Response any](
	w http.ResponseWriter,
	rpc plugimpl.RPC[Request, Response],
	err error,
) {
	if match := rpc.Errors().Match; match != nil {
		if id, value, ok := match(err); ok && value != nil {
			if info, found := plugimpl.LookupConstructor(rpc.Schema(), id); found {
				status := info.HTTPStatus
				if status == 0 {
					status = http.StatusBadRequest
				}
				writeError(w, status, info.Name, value, value)
				return
			}
		}
	}

	if remote, ok := errors.AsType[*plug.RemoteError](err); ok {
		status := http.StatusInternalServerError
		code := "internal"
		switch remote.Code {
		case plug.ErrorBadRequest:
			status, code = http.StatusBadRequest, "bad_request"
		case plug.ErrorUnauthenticated:
			status, code = http.StatusUnauthorized, "unauthenticated"
		case plug.ErrorPermissionDenied:
			status, code = http.StatusForbidden, "permission_denied"
		case plug.ErrorUnimplemented:
			status, code = http.StatusNotImplemented, "unimplemented"
		}
		writeError(w, status, code, remote, nil)
		return
	}

	writeError(w, http.StatusInternalServerError, "internal", err, nil)
}

type errorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitzero"`
}

func writeError(w http.ResponseWriter, status int, code string, err error, details any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	msg := err.Error()
	if status == http.StatusInternalServerError {
		msg = "internal server error"
	}
	json.MarshalEncode(jsontext.NewEncoder(w), errorResponse{
		Code:    code,
		Message: msg,
		Details: details,
	})
}

const maxRetainedBufferSize = 64 * 1024

type jsonBuffer struct {
	data bytes.Buffer
	enc  *jsontext.Encoder
}

var jsonBufPool sync.Pool

func encodeJSON(value any) (*jsonBuffer, error) {
	buf, _ := jsonBufPool.Get().(*jsonBuffer)
	if buf == nil {
		buf = &jsonBuffer{}
		buf.enc = jsontext.NewEncoder(&buf.data)
	}

	buf.data.Reset()
	buf.enc.Reset(&buf.data)
	if err := json.MarshalEncode(buf.enc, value); err != nil {
		putJSONBuffer(buf)
		return nil, err
	}

	return buf, nil
}

func putJSONBuffer(buf *jsonBuffer) {
	if buf.data.Cap() <= maxRetainedBufferSize {
		jsonBufPool.Put(buf)
	}
}
