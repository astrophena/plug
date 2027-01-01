# HTTP

A single Plug server can handle JSON routes and native RPCs.

| Interface   | Server                                                      | Client                                                  |
| ----------- | ----------------------------------------------------------- | ------------------------------------------------------- |
| JSON routes | `plughttp.New`, `createHTTPHandler`                         | Generated Go or TypeScript HTTP client, `curl`, `fetch` |
| Native Plug | `plugupgrade.NewServer`, `serveWebSocket`, `createHandler`  | Native Go or TypeScript client, Purl                    |

## JSON routes

Add an `http` clause to the [greeting service](intro.md) and rerun `go generate ./greeting`.

```plug
greeting.greet
  name: string
-> string
  public
  http GET "/greet/{name}"
```

After registering handlers on `srv`, serve the generated routes on port 8080.

```go
api, err := plughttp.New(srv, greeting.HTTPRoutes(srv), plughttp.Options{})
if err != nil {
	log.Fatal(err)
}
httpSrv := &http.Server{
	Addr:        "127.0.0.1:8080",
	Handler:     api,
	BaseContext: func(net.Listener) context.Context { return srv.Context() },
}
if err := httpSrv.ListenAndServe(); err != nil {
	log.Fatal(err)
}
```

```sh
$ curl http://127.0.0.1:8080/greet/Ada
"Hello, Ada!"
```

With this `BaseContext`, shutting down Plug cancels HTTP requests.
Shut down both `httpSrv` and `srv`.

Identify callers with `plughttp.Options.Authenticate`
or have middleware set a principal with `plug.WithPrincipal`.
The Plug server checks permissions on restricted methods.

### Generated clients

Generate the Go HTTP client in its own directory.
It uses only the standard library.

```sh
$ mkdir -p greetinghttp
$ plug generate -http-client -o greetinghttp/client.go greeting/schema.plug
```

The generated package uses the schema's package name.
Alias its import as `greetinghttp` in `cmd/client/main.go`.

```go
package main

import (
	"context"
	"fmt"
	"log"

	greetinghttp "example.com/greeting/greetinghttp"
)

func main() {
	c := greetinghttp.NewClient("http://127.0.0.1:8080")
	msg, err := c.Greet(context.Background(), greetinghttp.GreetRequest{Name: "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(msg)
}
```

`WithHTTPClient` and `WithHeader` configure its transport and default headers.

Generate TypeScript bindings (including `HTTPClient`, which uses `fetch`).

```sh
$ plug generate -ts -o greeting.ts greeting/schema.plug
```

```ts
import { HTTPClient } from "./greeting.ts";

const c = new HTTPClient("http://127.0.0.1:8080");
console.log(await c.greet({ name: "Ada" }));
```

TypeScript errors expose schema fields in `details`.
A required string field named `message` also sets `Error.message`.

### Route patterns

Paths must start with `/` and contain no query or fragment.
Plug rejects duplicate and ambiguous routes using `net/http.ServeMux` rules.
Each `{name}` placeholder matches a single path segment for a scalar or newtype field and must be unique.
A trailing `{name...}` captures the rest of the path, including slashes.
It requires a `string` or string newtype.
Omit an optional wildcard to match the root.
Clients escape each wildcard segment separately and escape ordinary `{name}` values as one segment.

### Requests

For `GET` and `DELETE`, fields come from the path and query and must be scalars, scalar newtypes, or lists of them.
Repeat query parameters for lists and omit absent optional values.
Pass each scalar once.
Use standard padded base64 for `bytes`, RFC 3339 (`time.RFC3339Nano`) for `time`,
decimal for integers, and `true` or `false` for `bool`.

Other verbs accept a JSON object (an empty body sets no fields).
Query values override body fields, and path values override both.
Duplicate JSON keys, trailing values, missing required fields, unknown fields, and unknown sum constructors are rejected.
`plughttp.Options.MaxBodyBytes` limits JSON bodies (`0` uses the server's `MaxFrameSize`).

### JSON values

Records use schema field names as keys.
Sums add `"type"` with the constructor name.

```json
{ "id": 42, "name": "Ada" }
{ "type": "admin", "level": 9 }
{ "type": "guest" }
```

| Schema value           | JSON                                                       |
| ---------------------- | ---------------------------------------------------------- |
| `bool`, `string`       | Boolean, string                                            |
| Integers, `f64`        | Number                                                     |
| Newtype                | Underlying scalar                                          |
| `bytes`                | Base64 string (`""` for empty or nil)                       |
| `time`                 | RFC 3339 string with optional fractional seconds and offsets |
| `list<T>`              | Array (`[]` for empty or nil, including nested lists)       |
| `map<K, V>`            | Object with string keys (`{}` for empty or nil)             |
| Absent optional field  | Omit on output, omit or use `null` on input                 |
| Present optional value | Contained value, including `0`, `false`, `""`, and `[]`    |

Use `encoding/json/v2` with generated Go values.
Go preserves the full 64-bit integer range.
TypeScript preserves the full 64-bit integer range, using `number` for safe integers and `bigint` outside the safe range.
Go HTTP clients keep unknown response constructors as raw JSON objects.
Native Go bindings encode unknown wire constructors as `{"type":"unknown","constructorID":123,"payload":"AA=="}`.

### Responses and errors

| Result                | Status              | Body                         |
| --------------------- | ------------------- | ---------------------------- |
| Value                 | 200 by default      | JSON value                   |
| Absent optional value | 200                 | `null`                       |
| `void`                | 204                 | Empty                        |
| Declared error        | `httpStatus` or 400 | `code`, `message`, `details` |

In Go, a non-void response with an `HTTPStatus() int` method can choose a status from 200 through 599.
Generated clients treat non-2xx statuses as errors.
Use a 2xx status that allows a JSON body when returning a value to those clients.

For a declared error, `code` names the constructor and `details` holds its fields.

```json
{ "code": "notFound", "message": "notFound: id=42", "details": { "id": 42 } }
```

Protocol errors include only `code` and `message`.

| Code                | Status |
| ------------------- | ------ |
| `bad_request`       | 400    |
| `unauthenticated`   | 401    |
| `permission_denied` | 403    |
| `internal`          | 500    |
| `unimplemented`     | 501    |

## Native Plug over HTTP

To serve native RPCs alongside JSON routes, import `go.astrophena.name/plug/plugupgrade`
and register both handlers before calling `ListenAndServe`.

```go
upgrade, err := plugupgrade.NewServer(srv, plugupgrade.Options{})
if err != nil {
	log.Fatal(err)
}
mux := http.NewServeMux()
mux.Handle("/plug", upgrade)
mux.Handle("/", api)
httpSrv.Handler = mux
```

Run `go mod tidy` to fetch the transport dependencies, then restart the server.
Set `plugupgrade.Options.Authenticate` or attach a principal to the request context.
Plug still runs its configured native authenticator and authorizer.

Purl uses HTTP/1.1 Upgrade for `http` and `https`, and WebSocket for `ws` and `wss`.

```sh
$ purl http://127.0.0.1:8080/plug
$ purl ws://127.0.0.1:8080/plug
```

In Go, pass a `plugupgrade.Dialer` to `plug.DialFunc`.

```go
d := new(plugupgrade.Dialer)
c, err := plug.DialFunc(ctx, func(ctx context.Context) (net.Conn, error) {
	return d.DialContext(ctx, "http://127.0.0.1:8080/plug")
}, &greeting.Schema, plug.ClientOptions{})
if err != nil {
	log.Fatal(err)
}
defer c.Close()
```

In TypeScript, connect directly to the WebSocket endpoint with `Client.connect`.

```ts
import { Client } from "./greeting.ts";

const c = await Client.connect("ws://127.0.0.1:8080/plug");
try {
  console.log(await c.greet({ name: "Ada" }));
} finally {
  await c.close();
}
```

In a Cloudflare Worker, `createHandler` from `@astrophena/plug/cloudflare` serves both `/plug` WebSocket upgrades and JSON routes from the same `createServer` instance
(use `createHTTPHandler` from `@astrophena/plug/server` for JSON routes alone).

```ts
import { createHandler } from "@astrophena/plug/cloudflare";
import { createServer } from "./greeting.ts";

const server = createServer({
  greet: (_ctx, req) => `Hello, ${req.name}!`,
});

export default { fetch: createHandler(server) };
```

`http.Server.Shutdown` does not manage hijacked connections, so call `plugupgrade.Server.Shutdown` too.
For raw streams over WebSocket and the byte-stream mapping, see the [protocol](protocol.md#websocket-transport).

## Schema browser

`plughttp.NewBrowser` serves HTML reference pages and `/index.md`
(see the [Go API](https://pkg.go.dev/go.astrophena.name/plug/plughttp#NewBrowser)).
To preview a schema locally, run `plug doc greeting/schema.plug`.
