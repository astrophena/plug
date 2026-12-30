// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
)

func BenchmarkMaterialize(b *testing.B) {
	batch := &planBatch{done: true, steps: []*planStep{{result: integer(1)}}}
	for name, leaf := range map[string]value{
		"concrete": integer(1),
		"promised": {data: &promise{batch: batch}},
	} {
		b.Run(name, func(b *testing.B) {
			v := leaf
			for range 32 {
				v = value{data: []value{integer(0), v}}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := materializeValue(v); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestMaterializeSharedValues(t *testing.T) {
	batch := &planBatch{done: true, steps: []*planStep{{result: integer(1)}}}
	p := &promise{batch: batch}
	shared := &record{fields: []field{{name: "id", value: integer(2)}}}
	ids := []value{{data: p}}
	r := &record{fields: []field{
		{name: "user", value: value{data: shared}},
		{name: "ids", value: value{data: ids}},
	}}
	m := &mapValue{entries: []mapEntry{{key: integer(0), val: value{data: r}}}}
	got, err := materializeValue(value{data: m})
	if err != nil {
		t.Fatal(err)
	}
	out := got.data.(*mapValue).entries[0].val.data.(*record).fields
	if out[0].value.data != shared || !equal(out[1].value.data.([]value)[0], integer(1)) {
		t.Fatalf("unexpected result %v", out)
	}
	if m.entries[0].val.data != r || r.fields[1].value.data.([]value)[0].data != p || ids[0].data != p {
		t.Fatal("materialization modified the input")
	}
}

func TestMaterializeDuplicateKeys(t *testing.T) {
	batch := &planBatch{done: true, steps: []*planStep{{result: integer(1)}}}
	p := value{data: &promise{batch: batch}}
	for _, keys := range [][2]value{{p, integer(1)}, {integer(1), p}} {
		m := &mapValue{entries: []mapEntry{{key: keys[0]}, {key: keys[1]}}}
		if _, err := materializeValue(value{data: m}); err == nil || err.Error() != "duplicate map key 1" {
			t.Fatalf("materializeValue() error = %v, want duplicate map key 1", err)
		}
	}
}

func TestPurlLazyBindingPipelining(t *testing.T) {
	cases := map[string]struct {
		source    string
		want      string
		wantCalls int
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
		"optional newtype and generic page": {
			source:    `greeter.listGreetings(cursor: greeter.getUser(id: 1).name).items[0].translations["es"]`,
			want:      `"Hola"`,
			wantCalls: 2,
			wantRTTs:  1,
		},
		"parse a promised timestamp locally": {
			source: `
let saved = greeter.saveGreeting(id: "2026-01-02T03:04:05Z", translations: {})
greeting(id: "copy", translations: {}, createdAt: saved.id).createdAt
`,
			want:      `time("2026-01-02T03:04:05Z")`,
			wantCalls: 1,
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
		"independent siblings in a binary expression": {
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
		"filter batches in one RTT": {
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
			s, calls := testSession(t)
			v, err := evaluate(t, s, tc.source)
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, format(v, 0), tc.want)
			testutil.AssertEqual(t, calls.count(), tc.wantCalls)
			testutil.AssertEqual(t, calls.writes.Load(), tc.wantRTTs)
		})
	}
}

func TestPurlPipelinedBindingCaching(t *testing.T) {
	s, calls := testSession(t)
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
	testutil.AssertEqual(t, calls.count(), 2)
	testutil.AssertEqual(t, calls.writes.Load(), int64(1))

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
	testutil.AssertEqual(t, calls.count(), 2)
	testutil.AssertEqual(t, calls.writes.Load(), int64(1))
}

func TestPurlShortCircuitAndErrors(t *testing.T) {
	t.Run("short-circuiting skips unevaluated RPCs", func(t *testing.T) {
		s, calls := testSession(t)
		for _, src := range []string{
			`false && (greeter.getUser(id: 1).id == 1)`,
			`true || (greeter.getUser(id: 1).id == 1)`,
		} {
			if _, err := evaluate(t, s, src); err != nil {
				t.Fatal(err)
			}
		}
		testutil.AssertEqual(t, calls.count(), 0)

		v, err := evaluate(t, s, `[1, 2, 3] | find(id => greeter.getUser(id: id).id == 1)`)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), "1")
		testutil.AssertEqual(t, calls.count(), 1)
	})

	t.Run("upstream error skips dependent and caches root cause", func(t *testing.T) {
		s, calls := testSession(t)
		s.trace = true
		_, err := evaluate(t, s, `
let missing = greeter.getUser(id: 0)
let follow = greeter.getUser(id: missing.id)
follow
`)
		appErr, ok := errors.AsType[*appError](err)
		if !ok || appErr.value.data.(*record).ctor != "notFound" {
			t.Fatalf("err = %v; want notFound appError", err)
		}
		trace := formatTrace(s.lastTrace, false)
		if !strings.Contains(trace, "[0] greeter.getUser [error]") || !strings.Contains(trace, "[1] greeter.getUser ← #0 [skipped]") {
			t.Fatalf("trace lost the failing dependency:\n%s", trace)
		}
		testutil.AssertEqual(t, calls.count(), 1)
		testutil.AssertEqual(t, calls.writes.Load(), int64(1))

		for _, name := range []string{"missing", "follow"} {
			_, err := evaluate(t, s, name)
			if _, ok := errors.AsType[*appError](err); !ok {
				t.Fatalf("%s err = %v; want cached appError", name, err)
			}
		}
		testutil.AssertEqual(t, calls.count(), 1)
	})

	t.Run("runtime extraction error keeps session open and caches upstream", func(t *testing.T) {
		s, calls := testSession(t)
		_, err := evaluate(t, s, `
let users = greeter.listUsers(limit: 2)
let u = greeter.getUser(id: users[99].id)
u
`)
		if err == nil || !strings.Contains(err.Error(), "list index out of range") {
			t.Fatalf("err = %v; want list index out of range", err)
		}
		testutil.AssertEqual(t, calls.count(), 1)

		v, err := evaluate(t, s, "users | count")
		if err != nil || format(v, 0) != "2" {
			t.Fatalf("users | count = (%v, %v)", v, err)
		}
		if _, err := evaluate(t, s, "greeter.ping()"); err != nil {
			t.Fatalf("post-error ping = %v", err)
		}
		testutil.AssertEqual(t, calls.count(), 2)
	})
}

func TestPurlPipelineChunking(t *testing.T) {
	s, calls := testSessionWithOptions(t, plug.ClientOptions{
		Pipelines: true,
		Limits:    plug.Limits{MaxPipelineSteps: 2},
	})

	v, err := evaluate(t, s, `[1, 2, 3, 4, 5] | map(id => greeter.getUser(id: id).id)`)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, format(v, 0), `[1, 2, 3, 4, 5]`)
	testutil.AssertEqual(t, calls.count(), 5)
	testutil.AssertEqual(t, calls.writes.Load(), int64(3))
}

func TestPurlWithoutPipelines(t *testing.T) {
	s, calls := testSessionWithOptions(t, plug.ClientOptions{})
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
	testutil.AssertEqual(t, calls.count(), 2)
	testutil.AssertEqual(t, calls.writes.Load(), int64(2))
}

func TestPurlEvaluationOrderingAndMutations(t *testing.T) {
	t.Run("separate statements execute strictly sequentially and stop on error", func(t *testing.T) {
		s, calls := testSession(t)
		_, err := evaluate(t, s, `
greeter.saveGreeting(id: "first", translations: {"en": "1"})
greeter.saveGreeting(id: "second", translations: {"en": "2"})
greeter.getUser(id: 0)
greeter.saveGreeting(id: "third", translations: {"en": "3"})
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, calls.snapshot(), []string{"save:first", "save:second", "getUser:0"})
	})

	t.Run("dependent mutation skips on upstream failure", func(t *testing.T) {
		s, calls := testSession(t)
		_, err := evaluate(t, s, `
let u = greeter.getUser(id: 0)
greeter.saveGreeting(id: u.name, translations: {"en": "hi"})
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, calls.snapshot(), []string{"getUser:0"})
	})

	t.Run("short-circuiting guards side effects", func(t *testing.T) {
		s, calls := testSession(t)
		v, err := evaluate(t, s, `
(greeter.getUser(id: 1).id == 999) && (greeter.saveGreeting(id: "skipped", translations: {"en": "no"}).id == "skipped")
`)
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), "false")
		testutil.AssertEqual(t, calls.snapshot(), []string{"getUser:1"})

		_, err = evaluate(t, s, `
(greeter.getUser(id: 0).id == 1) && (greeter.saveGreeting(id: "skipped2", translations: {"en": "no"}).id == "skipped2")
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, calls.snapshot(), []string{"getUser:1", "getUser:0"})
	})

	t.Run("sibling error propagation caches completed sibling bindings", func(t *testing.T) {
		s, calls := testSession(t)
		_, err := evaluate(t, s, `
let missing = greeter.getUser(id: 0)
let okUser = greeter.getUser(id: 1)
[missing, okUser]
`)
		if _, ok := errors.AsType[*appError](err); !ok {
			t.Fatalf("err = %v; want appError", err)
		}
		testutil.AssertEqual(t, calls.count(), 2)
		testutil.AssertEqual(t, calls.writes.Load(), int64(1))

		v, err := evaluate(t, s, "okUser.name")
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, format(v, 0), `"Alice"`)
		if _, err := evaluate(t, s, "missing"); err == nil {
			t.Fatal("expected cached error for missing")
		}
		testutil.AssertEqual(t, calls.count(), 2)
	})
}

func TestPurlTracer(t *testing.T) {
	t.Run("REPL toggle and pipelined trace formatting", func(t *testing.T) {
		s, _ := testSession(t)

		out, quit, err := s.command(":trace")
		if err != nil || quit || !strings.Contains(out, "enabled") || !s.trace {
			t.Fatalf(":trace = (%q, %v, %v), trace=%v", out, quit, err, s.trace)
		}

		if _, err := evaluate(t, s, "1 + 2"); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, formatTrace(s.lastTrace, false), "")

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
		server, _ := testServer(t)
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
