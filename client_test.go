// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug/plugimpl"
)

func TestClientErr(t *testing.T) {
	for name, want := range map[string]error{"close": ErrClientClosed, "disconnect": io.EOF} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, peer := blockedClient(t)
				testutil.AssertEqual(t, c.Err(), nil)

				if name == "close" {
					c.Close()
				} else {
					peer.w.(net.Conn).Close()
				}
				synctest.Wait()
				if err := c.Err(); !errors.Is(err, want) {
					t.Fatalf("Err() = %v; want %v", err, want)
				}
			})
		})
	}
}

func TestClientCancelWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := blockedClient(t)
		var (
			m           = plugimpl.NewRPC(c.schema, 1, plugimpl.StringCodec, plugimpl.StringCodec, plugimpl.ErrorCodec{})
			ctx, cancel = context.WithCancel(t.Context())
			msg         = strings.Repeat("request", 1024)
			done        = make(chan error, 1)
		)
		defer cancel()

		go func() {
			_, err := c.Call(ctx, m, msg)
			done <- err
		}()
		synctest.Wait() // The writer is blocked because the peer has not read the request.
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}

		queued, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if _, err := c.Call(queued, m, "queued"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued call = %v", err)
		}

		// Reusing an encoder must not change the bytes still owned by the writer.
		enc, err := plugimpl.EncodePooled(plugimpl.StringCodec, strings.Repeat("changed", 1024), c.limits.MaxListElements)
		if err != nil {
			t.Fatal(err)
		}
		defer plugimpl.ReleaseEncoder(enc)
		req, err := peer.readFrame()
		if err != nil {
			t.Fatal(err)
		}
		got, err := plugimpl.Decode(plugimpl.StringCodec, req.payload, c.limits.MaxListElements, 0)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, msg)
		cancelFrame, err := peer.readFrame()
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, cancelFrame.kind, frameCancel)
		testutil.AssertEqual(t, cancelFrame.requestID, req.requestID)

		var resp string
		go func() {
			var err error
			resp, err = c.Call(t.Context(), m, "next")
			done <- err
		}()
		req, err = peer.readFrame()
		if err != nil {
			t.Fatal(err)
		}
		data, err := plugimpl.Encode(plugimpl.StringCodec, "reply", c.limits.MaxListElements)
		if err != nil {
			t.Fatal(err)
		}
		if err := peer.writeResponse(req.requestID, data); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, resp, "reply")
	})
}

func TestClientCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			started  bool
			canceled bool
		)
		s, m := echoServer(t, func(ctx context.Context, v string) (string, error) {
			if v == "cancel" {
				started = true
				<-ctx.Done()
				canceled = true
				return "", ctx.Err()
			}
			return v, nil
		}, ServerOptions{})
		var (
			c           = connect(t, s, ClientOptions{})
			ctx, cancel = context.WithCancel(t.Context())
			done        = make(chan error, 1)
		)
		defer cancel()

		go func() {
			_, err := c.Call(ctx, m, "cancel")
			done <- err
		}()
		synctest.Wait()
		testutil.AssertEqual(t, started, true)

		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		synctest.Wait()
		testutil.AssertEqual(t, canceled, true)

		got, err := c.Call(t.Context(), m, "ok")
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, "ok")
	})
}

func TestClientMultiplexing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			release = make(chan struct{})
			unblock = sync.OnceFunc(func() { close(release) })
			started bool
		)
		defer unblock()

		s, m := echoServer(t, func(_ context.Context, v string) (string, error) {
			if v == "slow" {
				started = true
				<-release
			}
			return v, nil
		}, ServerOptions{})
		var (
			c    = connect(t, s, ClientOptions{})
			done = make(chan error, 1)
		)
		go func() {
			got, err := c.Call(t.Context(), m, "slow")
			if err == nil && got != "slow" {
				err = fmt.Errorf("slow response = %q", got)
			}
			done <- err
		}()
		synctest.Wait()
		testutil.AssertEqual(t, started, true)

		got, err := c.Call(t.Context(), m, "fast")
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, "fast")

		unblock()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestClientCompression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan CallEvent, 1)
		s, m := echoServer(t, nil, ServerOptions{
			Compression: true,
			ObserveCall: func(_ context.Context, e CallEvent) { events <- e },
		})
		var (
			c = connect(t, s, ClientOptions{
				Compression: true,
			})
			msg = strings.Repeat("compressible ", 200)
		)

		got, err := c.Call(t.Context(), m, msg)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, msg)

		e := <-events
		testutil.AssertEqual(t, e.Compressed, true)
		if e.PayloadSize <= len(msg) || e.CompressedSize <= 0 || e.CompressedSize >= e.PayloadSize {
			t.Fatalf("compression event = %+v", e)
		}
	})
}

func TestClientMaxFrameSize(t *testing.T) {
	t.Run("oversized client request", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, m := echoServer(t, nil, ServerOptions{})
			c := connect(t, s, ClientOptions{
				Limits: Limits{MaxFrameSize: 32},
			})

			_, err := c.Call(t.Context(), m, strings.Repeat("x", 64))
			if err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
				t.Fatalf("Call() = %v; want size limit error", err)
			}
			testutil.AssertEqual(t, c.Err(), nil)

			got, err := c.Call(t.Context(), m, "ok")
			if err != nil {
				t.Fatalf("Call() after oversized request: %v", err)
			}
			testutil.AssertEqual(t, got, "ok")
		})
	})

	t.Run("oversized server response", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, m := echoServer(t, func(_ context.Context, v string) (string, error) {
				if v == "big" {
					return strings.Repeat("y", 128), nil
				}
				return v, nil
			}, ServerOptions{
				Limits: Limits{MaxFrameSize: 32},
			})
			c := connect(t, s, ClientOptions{})

			_, err := c.Call(t.Context(), m, "big")
			checkError(t, err, ErrorInternal, "encode test.echo")
			testutil.AssertEqual(t, c.Err(), nil)

			got, err := c.Call(t.Context(), m, "ok")
			if err != nil {
				t.Fatalf("Call() after oversized response: %v", err)
			}
			testutil.AssertEqual(t, got, "ok")
		})
	})

	t.Run("oversized server application error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			sch := echoSchema("string")
			errCodec := plugimpl.ErrorCodec{
				Encode: func(e *plugimpl.Encoder, err error) (uint32, bool) {
					var target *oversizedAppError
					if !errors.As(err, &target) {
						return 0, false
					}
					plugimpl.StringCodec.Encode(e, target.msg)
					return 0x1234, true
				},
			}
			m := plugimpl.NewRPC(sch, 1, plugimpl.StringCodec, plugimpl.StringCodec, errCodec)
			s := newServer(t, sch, ServerOptions{
				Limits: Limits{MaxFrameSize: 32},
			})
			if err := s.RegisterHandlers(plugimpl.NewHandler(m, func(_ context.Context, v string) (string, error) {
				if v == "err" {
					return "", &oversizedAppError{msg: strings.Repeat("e", 128)}
				}
				return v, nil
			}, "Echo")); err != nil {
				t.Fatal(err)
			}
			c := connect(t, s, ClientOptions{})

			_, err := c.Call(t.Context(), m, "err")
			checkError(t, err, ErrorInternal, "encode test.echo")
			testutil.AssertEqual(t, c.Err(), nil)

			got, err := c.Call(t.Context(), m, "ok")
			if err != nil {
				t.Fatalf("Call() after oversized application error: %v", err)
			}
			testutil.AssertEqual(t, got, "ok")
		})
	})
}

type oversizedAppError struct{ msg string }

func (e *oversizedAppError) Error() string { return e.msg }

func TestDialFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, m := echoServer(t, nil, ServerOptions{})
		n := 0
		c, err := DialFunc(t.Context(), func(context.Context) (net.Conn, error) {
			n++
			return serveConn(t, s), nil
		}, s.Schema(), ClientOptions{
			Compression: true,
			Pipelines:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		testutil.AssertEqual(t, n, 2)
		testutil.AssertEqual(t, c.SupportsPipelines(), true)
		if _, err := c.Call(t.Context(), m, ""); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDialLegacyServerFallback(t *testing.T) {
	for name, tc := range map[string]struct {
		serverZstd bool
		clientZstd bool
		wantDials  int
	}{
		"no compression": {
			serverZstd: false,
			clientZstd: false,
			wantDials:  2,
		},
		"server supports compression": {
			serverZstd: true,
			clientZstd: true,
			wantDials:  2,
		},
		"server rejects compression": {
			serverZstd: false,
			clientZstd: true,
			wantDials:  3,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, m := echoServer(t, nil, ServerOptions{
					Compression: tc.serverZstd,
				})
				dials := 0
				c, err := DialFunc(t.Context(), func(context.Context) (net.Conn, error) {
					dials++
					return legacyConn(t, s), nil
				}, s.Schema(), ClientOptions{
					Compression: tc.clientZstd,
					Pipelines:   true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()

				testutil.AssertEqual(t, dials, tc.wantDials)
				testutil.AssertEqual(t, c.SupportsPipelines(), false)
				got, err := c.Call(t.Context(), m, "ok")
				if err != nil {
					t.Fatal(err)
				}
				testutil.AssertEqual(t, got, "ok")
			})
		})
	}
}

// legacyConn simulates a server that closes on an unknown pipeline flag.
func legacyConn(t *testing.T, s *Server) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	go func() {
		r := bufio.NewReader(server)
		hdr, err := r.Peek(helloHeaderSize)
		if err != nil || hdr[5]&flagPipeline != 0 {
			server.Close()
			return
		}
		s.ServeConn(t.Context(), newRawConn(t.Context(), server, r))
	}()
	return client
}

func TestNewClientConservativeDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, m := echoServer(t, nil, ServerOptions{})
		c, err := NewClient(t.Context(), legacyConn(t, s), s.Schema(), ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		testutil.AssertEqual(t, c.SupportsPipelines(), false)
		got, err := c.Call(t.Context(), m, "ok")
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, "ok")
	})
}

func TestDial(t *testing.T) {
	s, m := echoServer(t, nil, ServerOptions{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		ctx, cancel = context.WithCancel(t.Context())
		done        = make(chan error, 1)
	)
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	go func() { done <- s.Serve(ctx, ln) }()

	c, err := Dial(t.Context(), "tcp", ln.Addr().String(), s.Schema(), ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Call(t.Context(), m, ""); err != nil {
		t.Fatal(err)
	}
}

func connect(t testing.TB, s *Server, opts ClientOptions) *Client {
	t.Helper()
	c, err := NewClient(t.Context(), serveConn(t, s), s.Schema(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func checkError(t *testing.T, err error, code ErrorCode, msg string) {
	t.Helper()
	e, ok := errors.AsType[*RemoteError](err)
	if !ok {
		t.Fatalf("error = %v; want RemoteError", err)
	}
	testutil.AssertEqual(t, e.Code, code)
	if !strings.Contains(e.Message, msg) {
		t.Fatalf("message = %q; want %q", e.Message, msg)
	}
}

// blockedClient leaves request reads to the test.
func blockedClient(t *testing.T) (*Client, *framer) {
	t.Helper()
	var (
		sch        = echoSchema("string")
		peer, conn = net.Pipe()
		done       = make(chan error, 1)
	)
	t.Cleanup(func() { peer.Close() })
	go func() {
		_, err := readClientHello(peer)
		if err == nil {
			err = writeServerHello(peer, statusOK, sch, false)
		}
		done <- err
	}()
	c, err := NewClient(t.Context(), conn, sch, ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c, newFramer(peer, peer, c.limits, false)
}
