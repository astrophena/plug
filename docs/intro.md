# Using Plug

Build a service that replies `Hello, Ada!` when you call `greeting.greet`,
in Go or TypeScript.
Either client can call either server.

## Install and define the schema

Install `plug` with Go 1.27 or later.

```sh
$ go install go.astrophena.name/plug/cmd/plug@latest
```

Start in an empty directory and define the method in `greeting/schema.plug`.

```plug
// greeting greets callers by name.
package greeting

// greeting.greet returns a greeting.
greeting.greet
  // name is the person to greet.
  name: string
-> string public
```

Commit generated bindings with the schema.
Regenerate them whenever the schema or Plug version changes.

## Go

### Set up and generate

```sh
$ go mod init example.com/greeting
$ go get go.astrophena.name/plug
$ mkdir -p cmd/server cmd/client
```

Put the generator command in `greeting/generate.go`.

```go
package greeting

//go:generate plug generate -o greeting_plug.go schema.plug
```

Generate `greeting/greeting_plug.go`.

```sh
$ go generate ./greeting
```

### Run the server

In `cmd/server/main.go`, register the handler before serving requests.
The first call to `Serve` or `Invoke` closes registration.

```go
package main

import (
	"context"
	"log"
	"net"

	"example.com/greeting/greeting"
	"go.astrophena.name/plug"
)

func main() {
	srv, err := plug.NewServer(&greeting.Schema, plug.ServerOptions{})
	if err != nil {
		log.Fatal(err)
	}
	if err := greeting.RegisterHandlers(srv, greeting.Handlers{
		Greet: func(_ context.Context, req greeting.GreetRequest) (string, error) {
			return "Hello, " + req.Name + "!", nil
		},
	}); err != nil {
		log.Fatal(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:9000")
	if err != nil {
		log.Fatal(err)
	}
	if err := srv.Serve(context.Background(), l); err != nil {
		log.Fatal(err)
	}
}
```

Start the server with `go run ./cmd/server`.

### Call it

In `cmd/client/main.go`, pass the connection to the generated client.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"example.com/greeting/greeting"
	"go.astrophena.name/plug"
)

func main() {
	ctx := context.Background()
	c, err := plug.Dial(ctx, "tcp", "127.0.0.1:9000", &greeting.Schema, plug.ClientOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	msg, err := greeting.NewClient(c).Greet(ctx, greeting.GreetRequest{Name: "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(msg)
}
```

Run the client in another terminal.

```sh
$ go run ./cmd/client
Hello, Ada!
```

## TypeScript

### Set up and generate

Install `@astrophena/plug` with Node.js 22.18 or later and generate `greeting.ts`.

```sh
$ npm install @astrophena/plug
$ plug generate -ts -o greeting.ts greeting/schema.plug
```

Pass `-ts-target client` or `-ts-target server` to emit only one side.

### Run the server

In `server.ts`, bind the handlers and serve TCP connections on port 9000.

```ts
import net from "node:net";
import { connection } from "@astrophena/plug/node";
import { serveConnection } from "@astrophena/plug/server";
import { createServer } from "./greeting.ts";

const server = createServer({
  greet: (_ctx, req) => `Hello, ${req.name}!`,
});

net.createServer((socket) => {
  serveConnection(server, connection(socket)).catch(console.error);
}).listen(9000, "127.0.0.1");
```

Start the server with `node server.ts`.

### Call it

In `client.ts`, connect over TCP and call `greet`.

```ts
import net from "node:net";
import { connection } from "@astrophena/plug/node";
import { Client } from "./greeting.ts";

const client = await Client.connect(
  async () => connection(net.connect(9000, "127.0.0.1")),
);
try {
  console.log(await client.greet({ name: "Ada" }));
} finally {
  await client.close();
}
```

Run the client in another terminal.

```sh
$ node client.ts
Hello, Ada!
```

To connect over WebSocket from Node.js, a browser, or Cloudflare Workers,
pass a URL to `Client.connect` (see [HTTP](http.md#native-plug-over-http)).

## Cancellation and shutdown

Concurrent calls can share a client and its connection.
Canceling a call's `context.Context` (Go) or `AbortSignal` (TypeScript) stops the wait and asks the handler to stop.
The handler keeps its concurrency slot until it returns.

In Go, cancel the context passed to `Serve` to close the listener and connections,
and call `Server.Shutdown` to reject new calls, cancel active binary calls, and wait for handlers to return.
For [HTTP routes](http.md), derive request contexts from `Server.Context()`.
In TypeScript, call `server.shutdown()` to close active sessions, abort handlers, and wait for them to finish.

## Access control

To restrict a method, declare a permission such as `permission greeting.read`
and replace `public` with `requires greeting.read`.
In Go, set `ServerOptions.Security.Authenticate` and `Security.Authorize`.
In TypeScript, pass `authorize` to `createServer` and `authenticate` to the HTTP or WebSocket adapter
(or `principal` to `serveConnection`).
Authentication runs before the handshake, even for schema inspection.

See the [Go API](https://pkg.go.dev/go.astrophena.name/plug) for Go examples,
resource limits, raw streams, and local calls.
