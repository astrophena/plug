# Using Plug

Build a Go service that replies `Hello, Ada!` when you call `greeting.greet`.
Start in an empty directory with Go 1.27 or later.

## Set up

```sh
$ go mod init example.com/greeting
$ go get -tool go.astrophena.name/plug/cmd/plug
$ mkdir -p greeting cmd/server cmd/client
```

## Define and generate the service

Define the method in `greeting/schema.plug`.

```plug
// greeting greets callers by name.
package greeting

// greeting.greet returns a greeting.
greeting.greet
  // name is the person to greet.
  name: string
-> string public
```

Put the generator command in `greeting/generate.go`.

```go
package greeting

//go:generate go tool plug generate -o greeting_plug.go schema.plug
```

Generate `greeting/greeting_plug.go`.

```sh
$ go generate ./greeting
```

Commit the generated file with the schema.
Regenerate it whenever the schema or Plug version changes.

## Run the server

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

## Call it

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

## Cancellation and shutdown

Concurrent calls can share a client and its connection.
Canceling a call's context stops the wait and asks the handler to stop.
The handler keeps its concurrency slot until it returns.

Cancel the context passed to `Serve` to close the listener and connections.
Use `Server.Shutdown` to reject new calls, cancel active binary calls,
and wait for handlers to return.
For [HTTP routes](http.md), derive request contexts from `Server.Context()`.

## Access control

To restrict a method, declare a permission such as `permission greeting.read`
and replace `public` with `requires greeting.read`.
Set `ServerOptions.Security.Authenticate` to identify callers
and `Security.Authorize` to check permissions.
Authentication runs before the handshake, even for schema inspection.

See the [Go API](https://pkg.go.dev/go.astrophena.name/plug) for examples,
resource limits, raw streams, and local calls.
