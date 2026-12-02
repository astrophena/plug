# Using Plug

This guide builds and calls a Go service that greets callers by name.

## Set up

```sh
$ go mod init example.com/greeting
$ go get -tool go.astrophena.name/plug/cmd/plug
$ mkdir -p greeting cmd/server cmd/client
```

## Define and generate the service

Save `greeting/schema.plug`:

```plug
// greeting greets callers by name.
package greeting

// greeting.greet returns a greeting.
greeting.greet
  // name is the person to greet.
  name: string
-> string public
```

Save `greeting/generate.go`:

```go
package greeting

//go:generate go tool plug generate -o greeting_plug.go schema.plug
```

Generate the bindings (`Schema`, `Handlers`, and `Client`):

```sh
$ go generate ./greeting
```

Commit the generated file with the schema and regenerate it whenever the schema or Plug version changes.

## Run the server

Save `cmd/server/main.go`:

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

Register all handlers before serving; the first `Serve` or local call seals registration.
Start the server with `go run ./cmd/server`.

## Call it

Save `cmd/client/main.go`:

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

Run it in another terminal:

```sh
$ go run ./cmd/client
Hello, Ada!
```

## Cancellation, shutdown, and access

A `Client` multiplexes concurrent calls over one connection.
Canceling a call context stops waiting and asks the server to cancel the handler;
canceled handlers hold their concurrency slot until they return.

Cancel the context passed to `Serve` to close the listener and its connections,
or call `Server.Shutdown` to reject new calls, cancel active binary calls, and wait for handlers to return.
For JSON routes, derive HTTP request contexts from `Server.Context()` (see [HTTP](http.md)).

To restrict a method, declare a permission in the schema and replace `public` with `requires <permission>`.
Configure `ServerOptions.Security.Authenticate` (which runs before the handshake, including inspection) and `Security.Authorize` to enforce it.
See the [Go API](https://pkg.go.dev/go.astrophena.name/plug) for limits, raw streams, local calls, and security examples.
