// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"go.astrophena.name/base/testutil"
)

func TestHandshakeEncoding(t *testing.T) {
	var (
		family      [32]byte
		fingerprint [32]byte
	)
	for i := range family {
		family[i] = byte(i)
		fingerprint[i] = byte(32 + i)
	}
	for name, tc := range map[string]struct {
		inspect                     bool
		strict, compress, pipelines bool
		flags                       byte
	}{
		"call": {},
		"strict": {
			strict: true,
			flags:  2,
		},
		"compressed": {
			compress: true,
			flags:    4,
		},
		"pipelines": {
			pipelines: true,
			flags:     8,
		},
		"all call flags": {
			strict:    true,
			compress:  true,
			pipelines: true,
			flags:     2 | 4 | 8,
		},
		"inspect": {
			inspect: true,
			flags:   1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			conn := new(memoryConn)
			var err error
			if tc.inspect {
				err = writeInspectHello(conn)
			} else {
				err = writeCallHello(conn, tc.strict, tc.compress, tc.pipelines, family, fingerprint)
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []byte{'P', 'L', 'U', 'G', 1, tc.flags}
			if !tc.inspect {
				want = append(want, family[:16]...)
				want = append(want, fingerprint[:16]...)
			}
			testutil.AssertEqual(t, conn.Bytes(), want)
			got, err := readClientHello(conn)
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, got.inspect, tc.inspect)
			testutil.AssertEqual(t, got.version, wireVersion)
			testutil.AssertEqual(t, got.strict, tc.strict)
			testutil.AssertEqual(t, got.compression, tc.compress)
			testutil.AssertEqual(t, got.pipelines, tc.pipelines)
			if !tc.inspect {
				testutil.AssertEqual(t, got.family, [hashPrefixSize]byte(family[:hashPrefixSize]))
				testutil.AssertEqual(t, got.fingerprint, [hashPrefixSize]byte(fingerprint[:hashPrefixSize]))
			}
		})
	}
}

func TestServerHandshakeEncoding(t *testing.T) {
	sch := echoSchema("string")
	accepted := new(memoryConn)

	if err := writeServerHello(accepted, statusOK, sch, false); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, accepted.Bytes(), []byte{0})

	described := new(memoryConn)
	if err := writeServerHello(described, statusSchemaMismatch, sch, true); err != nil {
		t.Fatal(err)
	}
	status, err := readServerStatus(described)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := readServerDescription(described)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, status, statusSchemaMismatch)
	testutil.AssertEqual(t, remote, RemoteSchema{
		Version:     uint16(wireVersion),
		Family:      sch.Family,
		Fingerprint: sch.Fingerprint,
		Source:      sch.Source,
	})
}

func TestHandshakeCancellation(t *testing.T) {
	sch := echoSchema("string")
	for name, run := range map[string]func(context.Context, net.Conn) error{
		"client": func(ctx context.Context, conn net.Conn) error {
			_, err := NewClient(ctx, conn, sch, ClientOptions{})
			return err
		},
		"inspect": func(ctx context.Context, conn net.Conn) error {
			_, err := Inspect(ctx, conn)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var (
					conn, peer  = net.Pipe()
					ctx, cancel = context.WithCancel(t.Context())
					done        = make(chan error, 1)
				)
				defer peer.Close()
				defer cancel()
				go func() { done <- run(ctx, conn) }()
				synctest.Wait()
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("handshake = %v; want context.Canceled", err)
				}
			})
		})
	}
}

func TestHandshakeServerCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sch := echoSchema("string")
		sch.Methods = nil
		s, err := NewServer(sch, ServerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		conn, peer := net.Pipe()
		defer peer.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.ServeConn(ctx, conn) }()
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

type memoryConn struct {
	bytes.Buffer
}

func (*memoryConn) Close() error                     { return nil }
func (*memoryConn) LocalAddr() net.Addr              { return nil }
func (*memoryConn) RemoteAddr() net.Addr             { return nil }
func (*memoryConn) SetDeadline(time.Time) error      { return nil }
func (*memoryConn) SetReadDeadline(time.Time) error  { return nil }
func (*memoryConn) SetWriteDeadline(time.Time) error { return nil }

func TestInspect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := echoServer(t, nil, ServerOptions{})
		got, err := Inspect(t.Context(), serveConn(t, s))
		if err != nil {
			t.Fatal(err)
		}

		want := s.Schema()
		testutil.AssertEqual(t, got.Family, want.Family)
		testutil.AssertEqual(t, got.Fingerprint, want.Fingerprint)
		testutil.AssertEqual(t, got.Source, want.Source)
	})
}

func TestSchemaHandshake(t *testing.T) {
	for name, strict := range map[string]bool{"strict mismatch": true, "compatible fingerprint": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, m := echoServer(t, nil, ServerOptions{})
				sch := s.Schema()
				sch.Fingerprint[0] ^= 0xff

				c, err := NewClient(t.Context(), serveConn(t, s), sch, ClientOptions{
					StrictSchema: strict,
				})
				if strict {
					e, ok := errors.AsType[*SchemaMismatchError](err)
					if !ok {
						t.Fatalf("NewClient() = %v; want SchemaMismatchError", err)
					}
					testutil.AssertEqual(t, e.Remote.Source, sch.Source)
				} else {
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					if _, err := c.Call(t.Context(), m, ""); err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}
