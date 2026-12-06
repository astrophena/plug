// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/example/greeter"
)

func countedSession(t *testing.T, opts plug.ClientOptions, legacyServer bool) (*session, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	server, calls, _ := testServer(t)
	var (
		wg     sync.WaitGroup
		writes = new(atomic.Int64)
		s      = newSession(nil, &greeter.Schema)
	)
	s.dial = func(context.Context) (net.Conn, error) {
		c, peer := net.Pipe()
		wg.Go(func() {
			if legacyServer {
				// Reject flag bit 3 (flagPipeline) to simulate a pre-pipeline server.
				var hdr [6]byte
				if _, err := io.ReadFull(peer, hdr[:]); err != nil {
					peer.Close()
					return
				}
				if hdr[5]&(1<<3) != 0 {
					peer.Close()
					return
				}
				server.ServeConn(t.Context(), &prefixConn{Conn: peer, prefix: hdr[:]})
				return
			}
			server.ServeConn(t.Context(), peer)
		})
		return &hookConn{
			Conn:    c,
			onWrite: func() { writes.Add(1) },
		}, nil
	}
	t.Cleanup(func() {
		if s.client != nil {
			s.client.Close()
		}
		if err := server.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
		wg.Wait()
	})
	client, err := plug.DialFunc(t.Context(), s.dial, s.schema, opts)
	if err != nil {
		t.Fatal(err)
	}
	s.client = client
	// Reset counter after handshake writes.
	writes.Store(0)
	return s, calls, writes
}

type hookConn struct {
	net.Conn
	onWrite func()
}

func (c *hookConn) Write(p []byte) (int, error) {
	c.onWrite()
	return c.Conn.Write(p)
}

type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func TestPurlLazyBindingPipelining(t *testing.T) {
	cases := map[string]struct {
		source    string
		want      string
		wantCalls int64
		wantRTTs  int64
	}{
		"chained let bindings": {
			source: `
let users = greeter.listUsers(limit: 5)
let first = greeter.getUser(id: users[0].id)
first.name
`,
			want:      `"Alice"`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"derived let binding": {
			source: `
let users = greeter.listUsers(limit: 5)
let firstID = users[0].id
let first = greeter.getUser(id: firstID)
first.id
`,
			want:      `1`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"diamond dependency graph": {
			source: `
let users = greeter.listUsers(limit: 5)
let u1 = greeter.getUser(id: users[0].id)
let u2 = greeter.getUser(id: users[1].id)
greeter.saveGreeting(id: u1.name, translations: {"en": u2.name}).id
`,
			want:      `"Alice"`,
			wantCalls: 4,
			wantRTTs:  1,
		},
		"anonymous nested call": {
			source:    `greeter.getUser(id: greeter.listUsers(limit: 2)[1].id).id`,
			want:      `2`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"through user lambda": {
			source: `
let fetch = id => greeter.getUser(id: id)
let users = greeter.listUsers(limit: 2)
fetch(users[1].id).id
`,
			want:      `2`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"independent siblings in list and binary op": {
			source: `
let a = greeter.getUser(id: 1)
let b = greeter.getUser(id: 2)
a.name + ":" + b.name
`,
			want:      `"Alice:Alice"`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"reused binding calls once": {
			source: `
let u = greeter.getUser(id: 1)
greeter.saveGreeting(id: u.name, translations: {"en": u.name}).translations["en"]
`,
			want:      `"Alice"`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"chained map pipelines": {
			source:    `[1, 2] | map(id => greeter.getUser(id: id)) | map(u => greeter.saveGreeting(id: u.name, translations: {"en": "hi"}).id)`,
			want:      `["Alice", "Alice"]`,
			wantCalls: 4,
			wantRTTs:  1,
		},
		"filter and sortBy batch in one RTT": {
			source:    `[1, 2] | filter(id => greeter.getUser(id: id).id > 1) | count`,
			want:      `1`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"sortBy batches in one RTT": {
			source:    `[2, 1] | sortBy(id => greeter.getUser(id: id).id)`,
			want:      `[1, 2]`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"mixed local computation flushes cleanly": {
			source: `
let u = greeter.getUser(id: 1)
greeter.saveGreeting(id: "hi-" + u.name, translations: {"en": "ok"}).id
`,
			want:      `"hi-Alice"`,
			wantCalls: 2,
			wantRTTs:  2,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, calls, writes := countedSession(t, plug.ClientOptions{
				Compression: true,
				Pipelines:   true,
			}, false)
			v, err := evaluate(t, s, tc.source)
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, format(v, 0), tc.want)
			testutil.AssertEqual(t, calls.Load(), tc.wantCalls)
			testutil.AssertEqual(t, writes.Load(), tc.wantRTTs)
		})
	}
}

func TestPurlPipelinedBindingCaching(t *testing.T) {
	s, calls, writes := countedSession(t, plug.ClientOptions{Pipelines: true}, false)
	v, err := evaluate(t, s, `
let users = greeter.listUsers(limit: 2)
let firstID = users[0].id
let u = greeter.getUser(id: firstID)
u.name
`)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, format(v, 0), `"Alice"`)
	testutil.AssertEqual(t, calls.Load(), int64(2))
	testutil.AssertEqual(t, writes.Load(), int64(1))

	// Subsequent reads of intermediate lazy bindings must hit the local cache with 0 network calls.
	for expr, want := range map[string]string{
		"users | count": "2",
		"firstID":       "1",
		"u.id":          "1",
	} {
		got, err := evaluate(t, s, expr)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(got, 0), want)
	}
	testutil.AssertEqual(t, calls.Load(), int64(2))
	testutil.AssertEqual(t, writes.Load(), int64(1))
}

func TestPurlShortCircuitAndErrors(t *testing.T) {
	t.Run("short-circuiting skips unevaluated RPCs", func(t *testing.T) {
		s, calls, _ := countedSession(t, plug.ClientOptions{Pipelines: true}, false)
		for _, src := range []string{
			`false && (greeter.getUser(id: 1).id == 1)`,
			`true || (greeter.getUser(id: 1).id == 1)`,
		} {
			if _, err := evaluate(t, s, src); err != nil {
				t.Fatal(err)
			}
		}
		testutil.AssertEqual(t, calls.Load(), int64(0))

		// find stops at the first matching item.
		v, err := evaluate(t, s, `[1, 2, 3] | find(id => greeter.getUser(id: id).id == 1)`)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), "1")
		testutil.AssertEqual(t, calls.Load(), int64(1))
	})

	t.Run("upstream error skips dependent and caches root cause", func(t *testing.T) {
		s, calls, writes := countedSession(t, plug.ClientOptions{Pipelines: true}, false)
		_, err := evaluate(t, s, `
let missing = greeter.getUser(id: 0)
let follow = greeter.getUser(id: missing.id)
follow
`)
		appErr, ok := errors.AsType[*appError](err)
		if !ok || appErr.value.data.(*record).ctor != "notFound" {
			t.Fatalf("err = %v; want notFound appError", err)
		}
		// Only missing ran on the server; follow was skipped.
		testutil.AssertEqual(t, calls.Load(), int64(1))
		testutil.AssertEqual(t, writes.Load(), int64(1))

		// Both bindings cached the NotFound error without retrying.
		for _, name := range []string{"missing", "follow"} {
			_, err := evaluate(t, s, name)
			if _, ok := errors.AsType[*appError](err); !ok {
				t.Fatalf("%s err = %v; want cached appError", name, err)
			}
		}
		testutil.AssertEqual(t, calls.Load(), int64(1))
	})

	t.Run("runtime extraction error keeps session open and caches upstream", func(t *testing.T) {
		s, calls, _ := countedSession(t, plug.ClientOptions{Pipelines: true}, false)
		_, err := evaluate(t, s, `
let users = greeter.listUsers(limit: 2)
let u = greeter.getUser(id: users[99].id)
u
`)
		if err == nil || !strings.Contains(err.Error(), "list index out of range") {
			t.Fatalf("err = %v; want list index out of range", err)
		}
		// Only listUsers ran; getUser was skipped because index 99 failed on the server.
		testutil.AssertEqual(t, calls.Load(), int64(1))

		// Upstream users was cached; session remains usable.
		v, err := evaluate(t, s, "users | count")
		if err != nil || format(v, 0) != "2" {
			t.Fatalf("users | count = (%v, %v)", v, err)
		}
		if _, err := evaluate(t, s, "greeter.ping()"); err != nil {
			t.Fatalf("post-error ping = %v", err)
		}
		testutil.AssertEqual(t, calls.Load(), int64(2))
	})
}

func TestPurlPipelineChunking(t *testing.T) {
	s, calls, writes := countedSession(t, plug.ClientOptions{
		Pipelines: true,
		Limits:    plug.Limits{MaxPipelineSteps: 2},
	}, false)

	v, err := evaluate(t, s, `[1, 2, 3, 4, 5] | map(id => greeter.getUser(id: id).id)`)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, format(v, 0), `[1, 2, 3, 4, 5]`)
	testutil.AssertEqual(t, calls.Load(), int64(5))
	// 5 items with MaxPipelineSteps=2 -> 3 batches (2 + 2 + 1).
	testutil.AssertEqual(t, writes.Load(), int64(3))
}

func TestPurlLegacyServerFallback(t *testing.T) {
	s, calls, writes := countedSession(t, plug.ClientOptions{Pipelines: true}, true)
	testutil.AssertEqual(t, s.client.SupportsPipelines(), false)

	v, err := evaluate(t, s, `
let users = greeter.listUsers(limit: 2)
let first = greeter.getUser(id: users[0].id)
first.name
`)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, format(v, 0), `"Alice"`)
	testutil.AssertEqual(t, calls.Load(), int64(2))
	// Sequential fallback uses 2 separate requests.
	testutil.AssertEqual(t, writes.Load(), int64(2))
}

func TestPurlEvaluationOrderingAndMutations(t *testing.T) {
	newRecordingSession := func(t *testing.T) (*session, func() []string) {
		t.Helper()
		var (
			mu  sync.Mutex
			log []string
			wg  sync.WaitGroup
		)
		record := func(entry string) {
			mu.Lock()
			log = append(log, entry)
			mu.Unlock()
		}
		snapshot := func() []string {
			mu.Lock()
			defer mu.Unlock()
			out := make([]string, len(log))
			copy(out, log)
			return out
		}

		srv, err := plug.NewServer(&greeter.Schema, plug.ServerOptions{
			Security: plug.Security{
				Authenticate: func(context.Context, net.Conn) (plug.Principal, error) {
					return plug.Principal{Subject: "tester"}, nil
				},
				Authorize: func(context.Context, plug.Principal, string, plug.Method, any) error { return nil },
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := greeter.RegisterHandlers(srv, greeter.Handlers{
			Ping: func(context.Context) error { return nil },
			ListGreetings: func(context.Context, greeter.ListGreetingsRequest) (greeter.Page[greeter.Greeting], error) {
				return greeter.Page[greeter.Greeting]{}, nil
			},
			ListUsers: func(context.Context, greeter.ListUsersRequest) ([]greeter.User, error) {
				return nil, nil
			},
			GetUser: func(_ context.Context, req greeter.GetUserRequest) (greeter.User, error) {
				if req.ID == 0 {
					record("getUser:0:err")
					return greeter.User{}, &greeter.NotFound{ID: req.ID}
				}
				record("getUser:ok")
				return greeter.User{
					ID:     req.ID,
					Name:   "Alice",
					Labels: []string{},
					Role:   &greeter.Guest{},
				}, nil
			},
			SaveGreeting: func(_ context.Context, req greeter.SaveGreetingRequest) (greeter.Greeting, error) {
				record("save:" + req.ID)
				return greeter.Greeting{
					ID:           req.ID,
					Translations: req.Translations,
				}, nil
			},
		}); err != nil {
			t.Fatal(err)
		}

		s := newSession(nil, &greeter.Schema)
		s.dial = func(context.Context) (net.Conn, error) {
			c, peer := net.Pipe()
			wg.Go(func() { srv.ServeConn(t.Context(), peer) })
			return c, nil
		}
		t.Cleanup(func() {
			if s.client != nil {
				s.client.Close()
			}
			if err := srv.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
			wg.Wait()
		})
		if err := s.reconnect(t.Context()); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, s.client.SupportsPipelines(), true)
		return s, snapshot
	}

	t.Run("separate statements execute strictly sequentially and stop on error", func(t *testing.T) {
		s, snapshot := newRecordingSession(t)
		_, err := evaluate(t, s, `
greeter.saveGreeting(id: "first", translations: {"en": "1"})
greeter.saveGreeting(id: "second", translations: {"en": "2"})
greeter.getUser(id: 0)
greeter.saveGreeting(id: "third", translations: {"en": "3"})
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, snapshot(), []string{"save:first", "save:second", "getUser:0:err"})
	})

	t.Run("dependent mutation skips on upstream failure", func(t *testing.T) {
		s, snapshot := newRecordingSession(t)
		_, err := evaluate(t, s, `
let u = greeter.getUser(id: 0)
greeter.saveGreeting(id: u.name, translations: {"en": "hi"})
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, snapshot(), []string{"getUser:0:err"})
	})

	t.Run("short-circuiting guards side effects", func(t *testing.T) {
		s, snapshot := newRecordingSession(t)
		v, err := evaluate(t, s, `
(greeter.getUser(id: 1).id == 999) && (greeter.saveGreeting(id: "skipped", translations: {"en": "no"}).id == "skipped")
`)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), "false")
		testutil.AssertEqual(t, snapshot(), []string{"getUser:ok"})

		_, err = evaluate(t, s, `
(greeter.getUser(id: 0).id == 1) && (greeter.saveGreeting(id: "skipped2", translations: {"en": "no"}).id == "skipped2")
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, snapshot(), []string{"getUser:ok", "getUser:0:err"})
	})

	t.Run("sibling error propagation caches completed sibling bindings", func(t *testing.T) {
		s, calls, writes := countedSession(t, plug.ClientOptions{Pipelines: true}, false)
		_, err := evaluate(t, s, `
let missing = greeter.getUser(id: 0)
let okUser = greeter.getUser(id: 1)
[missing, okUser]
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, calls.Load(), int64(2))
		testutil.AssertEqual(t, writes.Load(), int64(1))

		// Both bindings were cached from the single pipeline batch (0 additional calls).
		v, err := evaluate(t, s, "okUser.name")
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), `"Alice"`)
		if _, err := evaluate(t, s, "missing"); err == nil {
			t.Fatal("expected cached error for missing")
		}
		testutil.AssertEqual(t, calls.Load(), int64(2))
	})
}

func TestPurlTracer(t *testing.T) {
	t.Run("REPL toggle and pipelined trace formatting", func(t *testing.T) {
		s, _, _ := countedSession(t, plug.ClientOptions{Pipelines: true}, false)

		out, quit, err := s.command(":trace")
		if err != nil || quit || !strings.Contains(out, "enabled") || !s.trace {
			t.Fatalf(":trace = (%q, %v, %v), trace=%v", out, quit, err, s.trace)
		}

		// Local expression produces no trace output.
		if _, err := evaluate(t, s, "1 + 2"); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, formatTrace(s.lastTrace, false), "")

		// Anonymous nested call shows 1 request, 2 pipelined calls, 1 suppressed, 1 RTT saved, and dependency arrow.
		if _, err := evaluate(t, s, `greeter.getUser(id: greeter.listUsers(limit: 2)[0].id)`); err != nil {
			t.Fatal(err)
		}
		plain := formatTrace(s.lastTrace, false)
		for _, want := range []string{
			"trace: 1 request, 2 calls (2 pipelined, 1 suppressed, 1 RTT saved)",
			"#1 pipeline (2 calls,",
			"[0] greeter.listUsers (suppressed)",
			"[1] greeter.getUser ← #0",
		} {
			if !strings.Contains(plain, want) {
				t.Fatalf("plain trace missing %q:\n%s", want, plain)
			}
		}

		colored := formatTrace(s.lastTrace, true)
		if !strings.Contains(colored, "\x1b[") {
			t.Fatalf("colored trace has no ANSI codes:\n%s", colored)
		}
		if uncolor(colored) != plain {
			t.Fatalf("uncolor(colored) != plain:\n%s\n---\n%s", uncolor(colored), plain)
		}

		out, _, err = s.command(":trace off")
		if err != nil || !strings.Contains(out, "disabled") || s.trace {
			t.Fatalf(":trace off = (%q, %v), trace=%v", out, err, s.trace)
		}
	})

	t.Run("CLI -trace writes to stderr without polluting -json stdout", func(t *testing.T) {
		server, _, _ := testServer(t)
		endpoint := serveTest(t, server, "tcp", "127.0.0.1:0")

		var stdout, stderr bytes.Buffer
		cmd := &Command{}
		env := &cli.Env{
			Args:   []string{"-json", "-trace", "-e", "let u = greeter.listUsers(limit: 2); greeter.getUser(id: u[0].id).name", endpoint},
			Getenv: func(string) string { return "" },
			Stdin:  strings.NewReader(""),
			Stdout: &stdout,
			Stderr: &stderr,
		}
		if err := cli.Run(cli.WithEnv(t.Context(), env), cmd); err != nil {
			t.Fatal(err)
		}

		var got string
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("stdout is not valid JSON (%q): %v", stdout.String(), err)
		}
		testutil.AssertEqual(t, got, "Alice")

		traceOut := stderr.String()
		for _, want := range []string{
			"trace: 1 request, 2 calls (2 pipelined, 1 RTT saved)",
			"greeter.listUsers",
			"greeter.getUser ← #0",
		} {
			if !strings.Contains(traceOut, want) {
				t.Fatalf("stderr trace missing %q:\n%s", want, traceOut)
			}
		}
	})
}
