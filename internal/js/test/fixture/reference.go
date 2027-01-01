// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:build ignore

// Reference implements the public interoperability test service.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plughttp"
	"go.astrophena.name/plug/plugimpl"
	"go.astrophena.name/plug/plugupgrade"
)

func sample() Item {
	return Item{
		ID:     42,
		Data:   []byte{0, 1, 2, 255},
		Labels: []string{"one", "two"},
		Choice: &Left{
			Label: "λ",
		},
	}
}

func referenceServer(ctx context.Context) error {
	server, err := plug.NewServer(&Schema, plug.ServerOptions{
		Compression: true,
		Security: plug.Security{
			Authorize: func(context.Context, plug.Principal, string, plug.Method, any) error { return nil },
		},
	})
	if err != nil {
		return err
	}
	if err := RegisterHandlers(server, Handlers{
		Echo:  func(_ context.Context, req EchoRequest) (Item, error) { return req.Item, nil },
		Files: func(_ context.Context, req FilesRequest) (string, error) { return req.Path.OrZero(), nil },
		Get: func(_ context.Context, req GetRequest) (Item, error) {
			if req.ID != 42 {
				return Item{}, &NotFound{
					ID: req.ID,
				}
			}
			return sample(), nil
		},
		Maybe: func(_ context.Context, req MaybeRequest) (plug.Option[Item], error) {
			if req.Present {
				return plug.Some(sample()), nil
			}
			return plug.None[Item](), nil
		},
		Numbers: func(_ context.Context, req NumbersRequest) (Numbers, error) { return req.Value, nil },
		Ping:    func(context.Context) error { return nil },
		Raw: func(_ context.Context, stream *plug.RawStream) error {
			conn, err := stream.Accept()
			if err != nil {
				return err
			}
			_, err = io.Copy(conn, conn)
			return errors.Join(err, conn.Close())
		},
		Wait: func(ctx context.Context, req WaitRequest) (string, error) {
			if req.Token == "cancel" {
				<-ctx.Done()
				return "", ctx.Err()
			}
			return req.Token, nil
		},
	}); err != nil {
		return err
	}
	authenticate := func(*http.Request) (plug.Principal, error) {
		return plug.Principal{
			Subject: "interop",
		}, nil
	}
	upgrade, err := plugupgrade.NewServer(server, plugupgrade.Options{
		Authenticate: authenticate,
	})
	if err != nil {
		return err
	}
	projection, err := plughttp.New(server, HTTPRoutes(server), plughttp.Options{
		Authenticate: authenticate,
	})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/plug", upgrade)
	mux.Handle("/", projection)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	if _, err := fmt.Fprintln(os.Stdout, "http://"+listener.Addr().String()); err != nil {
		return err
	}
	return httpServer.Serve(listener)
}

func referenceClient(ctx context.Context, target, tcpAddr string) error {
	var dialer net.Dialer
	connect := func() (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp", tcpAddr)
	}
	conn, err := connect()
	if err != nil {
		return err
	}
	runtime, err := plug.NewClient(ctx, conn, &Schema, plug.ClientOptions{
		Compression: true,
		Pipelines:   true,
	})
	if err != nil {
		return err
	}
	client := NewClient(runtime)
	defer client.Close()
	value := sample()
	value.Note = plug.Some(strings.Repeat("compressible", 1000))
	got, err := client.Echo(ctx, EchoRequest{
		Item: value,
	})
	if err != nil || !reflect.DeepEqual(got, value) {
		return fmt.Errorf("native echo: %v; equal=%v", err, reflect.DeepEqual(got, value))
	}
	if _, err := client.Get(ctx, GetRequest{
		ID: 999,
	}); err == nil {
		return errors.New("missing declared error")
	} else if _, ok := errors.AsType[*NotFound](err); !ok {
		return fmt.Errorf("declared error: %w", err)
	}
	if err := client.Ping(ctx); err != nil {
		return err
	}
	if err := referencePipeline(ctx, runtime, value); err != nil {
		return err
	}
	conn, err = connect()
	if err != nil {
		return err
	}
	raw, err := OpenRaw(ctx, conn, plug.ClientOptions{
		Compression: true,
	})
	if err != nil {
		return err
	}
	if _, err := raw.Write([]byte("raw interop")); err != nil {
		return err
	}
	buf := make([]byte, len("raw interop"))
	if _, err := io.ReadFull(raw, buf); err != nil {
		return err
	}
	if string(buf) != "raw interop" {
		return errors.New("raw echo mismatch")
	}
	if err := raw.Close(); err != nil {
		return err
	}
	conn, err = connect()
	if err != nil {
		return err
	}
	remote, err := plug.Inspect(ctx, conn)
	if err != nil || remote.Source != Schema.Source {
		return fmt.Errorf("inspect: %v; source equal=%v", err, remote.Source == Schema.Source)
	}
	body, err := json.Marshal(EchoRequest{
		Item: sample(),
	})
	if err != nil {
		return err
	}
	response, err := http.Post(target+"/echo", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	data, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	var echoed Item
	if err := json.Unmarshal(data, &echoed); err != nil {
		return err
	}
	if response.StatusCode != 200 || !reflect.DeepEqual(echoed, sample()) {
		return fmt.Errorf("HTTP echo: status %d; %s", response.StatusCode, data)
	}
	return nil
}

func referencePipeline(ctx context.Context, client *plug.Client, value Item) error {
	value.Note = plug.Some(strings.Repeat("compressible", 1000))
	pipeline := client.Pipeline()
	first := pipeline.Call(methodEcho, EchoRequest{Item: value})
	first.SuppressResponse()
	echo := pipeline.CallOps(methodEcho, []plug.PipelineOp{
		plug.SpliceOp(first.Step(), nil, plugimpl.NamedType("Item")),
	})
	label := pipeline.CallOps(methodWait, []plug.PipelineOp{
		plug.SpliceOp(echo.Step(), []plug.PathSegment{
			plug.FieldPath("choice"),
			plug.FieldPath("label"),
		}, plugimpl.PrimitiveType("string")),
	})
	if err := pipeline.Do(ctx); err != nil {
		return fmt.Errorf("run pipeline: %w", err)
	}
	if got, err := first.Value(); err != nil || !reflect.DeepEqual(got, Item{}) {
		return fmt.Errorf("suppressed pipeline echo: got %+v, error %v", got, err)
	}
	if got, err := echo.Value(); err != nil || !reflect.DeepEqual(got, value) {
		return fmt.Errorf("pipeline echo: error %v, equal=%v", err, reflect.DeepEqual(got, value))
	}
	if got, err := label.Value(); err != nil || got != "λ" {
		return fmt.Errorf("pipeline label: got %q, error %v", got, err)
	}
	return nil
}

func vectors() error {
	value := sample()
	encoded, err := plugimpl.Encode(codecItem, value, plug.DefaultMaxListElements)
	if err != nil {
		return err
	}
	numbers := Numbers{
		Flag:     true,
		Signed:   -2147483648,
		Unsigned: 4294967295,
		Large:    -9007199254740991,
		Largest:  9007199254740991,
		Floating: 1.25,
		Nested:   [][]uint32{{0, 1}, {}},
		Second:   plug.Some(false),
	}
	numbersWire, err := plugimpl.Encode(codecNumbers, numbers, plug.DefaultMaxListElements)
	if err != nil {
		return err
	}
	compressor, err := zstd.NewWriter(nil, zstd.WithWindowSize(1<<20), zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return err
	}
	defer compressor.Close()
	compressed := compressor.EncodeAll(bytes.Repeat([]byte("abc"), 700000), nil)
	data, err := json.Marshal(map[string]any{
		"item":                  value,
		"item_wire":             hex.EncodeToString(encoded),
		"numbers":               numbers,
		"numbers_wire":          hex.EncodeToString(numbersWire),
		"compressed_large":      base64.StdEncoding.EncodeToString(compressed),
		"compressed_large_size": 2100000,
	})
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if len(os.Args) < 2 {
		return errors.New("usage: reference server|client|vectors [URL]")
	}
	switch os.Args[1] {
	case "server":
		return referenceServer(ctx)
	case "client":
		if len(os.Args) != 4 {
			return errors.New("client requires an HTTP URL and TCP address")
		}
		return referenceClient(ctx, os.Args[2], os.Args[3])
	case "vectors":
		return vectors()
	default:
		return errors.New("unknown reference command")
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
