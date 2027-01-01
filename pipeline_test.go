// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug/plugimpl"
)

type pipeUser struct {
	ID    int64
	Name  string
	Tags  map[string]string
	Role  pipeRole
	Email Option[string]
}

type pipeRole interface{ isPipeRole() }
type pipeAdmin struct{ Level uint32 }
type pipeGuest struct{}

func (*pipeAdmin) isPipeRole() {}
func (*pipeGuest) isPipeRole() {}

type pipePage[T any] struct {
	Items      []T
	NextCursor Option[string]
}

type pipeNotFound struct{ ID int64 }

func (e *pipeNotFound) Error() string { return fmt.Sprintf("notFound(%d)", e.ID) }

const (
	pipeMethodListUsers uint32 = 0x1001
	pipeMethodGetUser   uint32 = 0x1002
	pipeMethodListPage  uint32 = 0x1003
	pipeMethodSaveNote  uint32 = 0x1004
	pipeMethodEchoU32   uint32 = 0x1005
	pipeMethodTakeRaw   uint32 = 0x1006

	pipeCtorAdmin    uint32 = 0x2001
	pipeCtorGuest    uint32 = 0x2002
	pipeCtorNotFound uint32 = 0x2003
)

func pipelineTestSchema() *Schema {
	return &Schema{
		Package: "pipetest",
		Major:   1,
		Family:  plugimpl.FamilyFingerprint("pipetest", 1),
		Source:  "package pipetest version 1\n",
		Types: []Type{
			{
				Name:       "UserID",
				Kind:       TypeNewtype,
				Underlying: "i64",
			},
			{
				Name:       "OtherID",
				Kind:       TypeNewtype,
				Underlying: "i64",
			},
			{
				Name:       "Cursor",
				Kind:       TypeNewtype,
				Underlying: "string",
			},
			{
				Name: "Role",
				Kind: TypeSum,
				Constructors: []Constructor{
					{
						Name: "admin",
						ID:   pipeCtorAdmin,
						Fields: []Field{
							{Name: "level", Type: plugimpl.PrimitiveType("u32")},
						},
					},
					{
						Name: "guest",
						ID:   pipeCtorGuest,
					},
				},
			},
			{
				Name: "User",
				Kind: TypeRecord,
				Constructors: []Constructor{
					{
						Name: "user",
						ID:   0x2010,
						Fields: []Field{
							{Name: "id", Type: plugimpl.NamedType("UserID")},
							{Name: "name", Type: plugimpl.PrimitiveType("string")},
							{Name: "tags", Type: plugimpl.MapType(plugimpl.PrimitiveType("string"), plugimpl.PrimitiveType("string"))},
							{Name: "role", Type: plugimpl.NamedType("Role")},
							{Name: "email", Type: plugimpl.OptionalType(plugimpl.PrimitiveType("string"))},
						},
					},
				},
			},
			{
				Name:       "Page",
				TypeParams: []string{"T"},
				Kind:       TypeRecord,
				Constructors: []Constructor{
					{
						Name: "page",
						ID:   0x2011,
						Fields: []Field{
							{Name: "items", Type: plugimpl.ListType(plugimpl.TypeParamType("T"))},
							{Name: "nextCursor", Type: plugimpl.OptionalType(plugimpl.NamedType("Cursor"))},
						},
					},
				},
			},
			{
				Name:  "LookupError",
				Kind:  TypeSum,
				Error: true,
				Constructors: []Constructor{
					{
						Name: "notFound",
						ID:   pipeCtorNotFound,
						Fields: []Field{
							{Name: "id", Type: plugimpl.NamedType("UserID")},
						},
					},
				},
			},
		},
		Methods: []Method{
			{
				Name:     "pipetest.listUsers",
				ID:       pipeMethodListUsers,
				Fields:   []Field{{Name: "limit", Type: plugimpl.PrimitiveType("u32")}},
				Response: plugimpl.ListType(plugimpl.NamedType("User")),
				Public:   true,
			},
			{
				Name:     "pipetest.getUser",
				ID:       pipeMethodGetUser,
				Fields:   []Field{{Name: "id", Type: plugimpl.NamedType("UserID")}},
				Response: plugimpl.NamedType("User"),
				Error:    "LookupError",
				Public:   true,
			},
			{
				Name:     "pipetest.listPage",
				ID:       pipeMethodListPage,
				Fields:   []Field{{Name: "cursor", Type: plugimpl.OptionalType(plugimpl.NamedType("Cursor"))}},
				Response: plugimpl.NamedType("Page", plugimpl.NamedType("User")),
				Public:   true,
			},
			{
				Name: "pipetest.saveNote",
				ID:   pipeMethodSaveNote,
				Fields: []Field{
					{Name: "title", Type: plugimpl.PrimitiveType("string")},
					{Name: "meta", Type: plugimpl.MapType(plugimpl.PrimitiveType("string"), plugimpl.PrimitiveType("string"))},
					{Name: "author", Type: plugimpl.OptionalType(plugimpl.NamedType("User"))},
				},
				Response: plugimpl.PrimitiveType("string"),
				Public:   true,
			},
			{
				Name:     "pipetest.echoU32",
				ID:       pipeMethodEchoU32,
				Fields:   []Field{{Name: "n", Type: plugimpl.PrimitiveType("u32")}},
				Response: plugimpl.PrimitiveType("u32"),
				Public:   true,
			},
			{
				Name:     "pipetest.takeRaw",
				ID:       pipeMethodTakeRaw,
				Response: plugimpl.PrimitiveType("raw"),
				Public:   true,
			},
		},
	}
}

var codecPipeRole = plugimpl.Codec[pipeRole]{
	Encode: func(e *plugimpl.Encoder, v pipeRole) {
		switch x := v.(type) {
		case *pipeAdmin:
			m := e.BeginSum(pipeCtorAdmin)
			plugimpl.U32Codec.Encode(e, x.Level)
			e.EndValue(m)
		case *pipeGuest:
			m := e.BeginSum(pipeCtorGuest)
			e.EndValue(m)
		default:
			e.Unsupported("Role", v)
		}
	},
	Decode: func(d *plugimpl.Decoder) pipeRole {
		id, m := d.BeginSum()
		switch id {
		case pipeCtorAdmin:
			v := &pipeAdmin{Level: plugimpl.U32Codec.Decode(d)}
			d.FinishValue(m)
			return v
		case pipeCtorGuest:
			d.FinishValue(m)
			return &pipeGuest{}
		default:
			d.UnknownConstructor("Role", id)
			return nil
		}
	},
}

var codecPipeUser = plugimpl.Codec[pipeUser]{
	Encode: func(e *plugimpl.Encoder, v pipeUser) {
		m := e.BeginRecord()
		plugimpl.I64Codec.Encode(e, v.ID)
		plugimpl.StringCodec.Encode(e, v.Name)
		plugimpl.MapCodec(plugimpl.StringCodec, plugimpl.StringCodec).Encode(e, v.Tags)
		codecPipeRole.Encode(e, v.Role)
		if v.Email.Present() {
			plugimpl.OptionalCodec(plugimpl.StringCodec).Encode(e, v.Email)
		}
		e.EndValue(m)
	},
	Decode: func(d *plugimpl.Decoder) pipeUser {
		m := d.BeginRecord()
		v := pipeUser{
			ID:    plugimpl.I64Codec.Decode(d),
			Name:  plugimpl.StringCodec.Decode(d),
			Tags:  plugimpl.MapCodec(plugimpl.StringCodec, plugimpl.StringCodec).Decode(d),
			Role:  codecPipeRole.Decode(d),
			Email: plugimpl.OptionalCodec(plugimpl.StringCodec).Decode(d),
		}
		d.FinishValue(m)
		return v
	},
}

var codecPipePageUser = plugimpl.Codec[pipePage[pipeUser]]{
	Encode: func(e *plugimpl.Encoder, v pipePage[pipeUser]) {
		m := e.BeginRecord()
		plugimpl.ListCodec(codecPipeUser).Encode(e, v.Items)
		if v.NextCursor.Present() {
			plugimpl.OptionalCodec(plugimpl.StringCodec).Encode(e, v.NextCursor)
		}
		e.EndValue(m)
	},
	Decode: func(d *plugimpl.Decoder) pipePage[pipeUser] {
		m := d.BeginRecord()
		v := pipePage[pipeUser]{
			Items:      plugimpl.ListCodec(codecPipeUser).Decode(d),
			NextCursor: plugimpl.OptionalCodec(plugimpl.StringCodec).Decode(d),
		}
		d.FinishValue(m)
		return v
	},
}

type saveNoteReq struct {
	Title  string
	Meta   map[string]string
	Author Option[pipeUser]
}

var codecSaveNoteReq = plugimpl.Codec[saveNoteReq]{
	Encode: func(e *plugimpl.Encoder, v saveNoteReq) {
		plugimpl.StringCodec.Encode(e, v.Title)
		plugimpl.MapCodec(plugimpl.StringCodec, plugimpl.StringCodec).Encode(e, v.Meta)
		if v.Author.Present() {
			plugimpl.OptionalCodec(codecPipeUser).Encode(e, v.Author)
		}
	},
	Decode: func(d *plugimpl.Decoder) saveNoteReq {
		v := saveNoteReq{
			Title:  plugimpl.StringCodec.Decode(d),
			Meta:   plugimpl.MapCodec(plugimpl.StringCodec, plugimpl.StringCodec).Decode(d),
			Author: plugimpl.OptionalCodec(codecPipeUser).Decode(d),
		}
		d.IgnoreRemaining()
		return v
	},
}

var pipeLookupErrors = plugimpl.ErrorCodec{
	Encode: func(e *plugimpl.Encoder, err error) (uint32, bool) {
		var nf *pipeNotFound
		if !errors.As(err, &nf) || nf == nil {
			return 0, false
		}
		plugimpl.I64Codec.Encode(e, nf.ID)
		return pipeCtorNotFound, true
	},
	Decode: func(d *plugimpl.Decoder, id uint32) error {
		if id != pipeCtorNotFound {
			d.UnknownConstructor("LookupError", id)
			return nil
		}
		v := &pipeNotFound{ID: plugimpl.I64Codec.Decode(d)}
		d.IgnoreRemaining()
		return v
	},
}

type pipeRPCs struct {
	listUsers plugimpl.RPC[uint32, []pipeUser]
	getUser   plugimpl.RPC[int64, pipeUser]
	listPage  plugimpl.RPC[Option[string], pipePage[pipeUser]]
	saveNote  plugimpl.RPC[saveNoteReq, string]
	echoU32   plugimpl.RPC[uint32, uint32]
}

type pipeHandlers struct {
	getUser  func(context.Context, int64) (pipeUser, error)
	saveNote func(context.Context, saveNoteReq) (string, error)
	echoU32  func(context.Context, uint32) (uint32, error)
}

func newPipelineTestServer(t testing.TB, opts ServerOptions, h pipeHandlers) (*Server, pipeRPCs) {
	t.Helper()
	sch := pipelineTestSchema()
	rpcs := pipeRPCs{
		listUsers: plugimpl.NewRPC(sch, pipeMethodListUsers, plugimpl.U32Codec, plugimpl.ListCodec(codecPipeUser), plugimpl.ErrorCodec{}),
		getUser:   plugimpl.NewRPC(sch, pipeMethodGetUser, plugimpl.I64Codec, codecPipeUser, pipeLookupErrors),
		listPage:  plugimpl.NewRPC(sch, pipeMethodListPage, plugimpl.OptionalCodec(plugimpl.StringCodec), codecPipePageUser, plugimpl.ErrorCodec{}),
		saveNote:  plugimpl.NewRPC(sch, pipeMethodSaveNote, codecSaveNoteReq, plugimpl.StringCodec, plugimpl.ErrorCodec{}),
		echoU32:   plugimpl.NewRPC(sch, pipeMethodEchoU32, plugimpl.U32Codec, plugimpl.U32Codec, plugimpl.ErrorCodec{}),
	}
	takeRaw := plugimpl.NewRawRPC(sch, pipeMethodTakeRaw, plugimpl.VoidCodec, plugimpl.ErrorCodec{})

	users := map[int64]pipeUser{
		1: {
			ID:    1,
			Name:  "Alice",
			Tags:  map[string]string{"team": "core", "lang": "go"},
			Role:  &pipeAdmin{Level: 7},
			Email: Some("alice@example.test"),
		},
		2: {
			ID:   2,
			Name: "Bob",
			Tags: map[string]string{"team": "ops"},
			Role: &pipeGuest{},
		},
	}

	listUsers := func(context.Context, uint32) ([]pipeUser, error) {
		return []pipeUser{users[1], users[2]}, nil
	}
	if h.getUser == nil {
		h.getUser = func(_ context.Context, id int64) (pipeUser, error) {
			u, ok := users[id]
			if !ok {
				return pipeUser{}, &pipeNotFound{ID: id}
			}
			return u, nil
		}
	}
	listPage := func(_ context.Context, cursor Option[string]) (pipePage[pipeUser], error) {
		cur, ok := cursor.Value()
		if !ok {
			return pipePage[pipeUser]{
				Items:      []pipeUser{users[1]},
				NextCursor: Some("page2"),
			}, nil
		}
		if cur == "page2" {
			return pipePage[pipeUser]{
				Items: []pipeUser{users[2]},
			}, nil
		}
		return pipePage[pipeUser]{}, nil
	}
	if h.saveNote == nil {
		h.saveNote = func(_ context.Context, req saveNoteReq) (string, error) {
			author := "none"
			if a, ok := req.Author.Value(); ok {
				author = a.Name
			}
			return fmt.Sprintf("%s:%s:%s", req.Title, req.Meta["team"], author), nil
		}
	}
	if h.echoU32 == nil {
		h.echoU32 = func(_ context.Context, n uint32) (uint32, error) { return n, nil }
	}

	s := newServer(t, sch, opts)
	if err := s.RegisterHandlers(
		plugimpl.NewHandler(rpcs.listUsers, listUsers, "ListUsers"),
		plugimpl.NewHandler(rpcs.getUser, h.getUser, "GetUser"),
		plugimpl.NewHandler(rpcs.listPage, listPage, "ListPage"),
		plugimpl.NewHandler(rpcs.saveNote, h.saveNote, "SaveNote"),
		plugimpl.NewHandler(rpcs.echoU32, h.echoU32, "EchoU32"),
		plugimpl.NewRawHandler(takeRaw, func(context.Context, plugimpl.Void, *RawStream) error { return nil }, "TakeRaw"),
	); err != nil {
		t.Fatal(err)
	}
	return s, rpcs
}

// countingConn counts frame writes initiated by the client after handshake.
type countingConn struct {
	net.Conn
	writes atomic.Int64
}

func (c *countingConn) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

func BenchmarkPipelineRoundTrip(b *testing.B) {
	s, rpcs := newPipelineTestServer(b, ServerOptions{}, pipeHandlers{})
	c := connect(b, s, ClientOptions{Pipelines: true})
	path := []PathSegment{IndexPath(0), FieldPath("id")}
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		p := c.Pipeline()
		users := p.Call(rpcs.listUsers, 2)
		users.SuppressResponse()
		user := p.CallOps(rpcs.getUser, []PipelineOp{
			SpliceOp(users.Step(), path, plugimpl.NamedType("UserID")),
		})
		if err := p.Do(ctx); err != nil {
			b.Fatal(err)
		}
		if got, err := user.Value(); err != nil || got.ID != 1 {
			b.Fatalf("getUser = (%+v, %v)", got, err)
		}
	}
}

func TestPipelineDiamondParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			arrived = make(chan int64, 2)
			release = make(chan struct{})
			unblock = sync.OnceFunc(func() { close(release) })
		)
		defer unblock()

		s, rpcs := newPipelineTestServer(t, ServerOptions{Compression: true}, pipeHandlers{
			getUser: func(_ context.Context, id int64) (pipeUser, error) {
				arrived <- id
				<-release
				if id == 1 {
					return pipeUser{ID: 1, Name: "Alice", Tags: map[string]string{"team": "core"}, Role: &pipeAdmin{Level: 7}}, nil
				}
				return pipeUser{ID: 2, Name: "Bob", Tags: map[string]string{"team": "ops"}, Role: &pipeGuest{}}, nil
			},
		})

		rawConn := serveConn(t, s)
		counted := &countingConn{Conn: rawConn}
		c, err := NewClient(t.Context(), counted, s.Schema(), ClientOptions{
			Compression: true,
			Pipelines:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		testutil.AssertEqual(t, c.SupportsPipelines(), true)

		writesBefore := counted.writes.Load()

		p := c.Pipeline()
		p0 := p.Call(rpcs.listUsers, 10)
		p0.SuppressResponse()
		p1 := p.CallOps(rpcs.getUser, []PipelineOp{
			SpliceOp(p0.Step(), []PathSegment{IndexPath(0), FieldPath("id")}, plugimpl.NamedType("UserID")),
		})
		p2 := p.CallOps(rpcs.getUser, []PipelineOp{
			SpliceOp(p0.Step(), []PathSegment{IndexPath(1), FieldPath("id")}, plugimpl.NamedType("UserID")),
		})

		teamKey, _ := plugimpl.Encode(plugimpl.StringCodec, "team", DefaultMaxListElements)
		mapPrefix := append([]byte{1}, teamKey...)
		p3 := p.CallOps(rpcs.saveNote, []PipelineOp{
			SpliceOp(p1.Step(), []PathSegment{FieldPath("name")}, plugimpl.PrimitiveType("string")),
			LiteralOp(mapPrefix),
			SpliceOp(p2.Step(), []PathSegment{FieldPath("tags"), MapKeyPath(teamKey)}, plugimpl.PrimitiveType("string")),
			SpliceOp(p1.Step(), nil, plugimpl.OptionalType(plugimpl.NamedType("User"))),
		})

		done := make(chan error, 1)
		go func() { done <- p.Do(t.Context()) }()

		// Both lookups must start before either can finish.
		got1 := <-arrived
		got2 := <-arrived
		if got1 == got2 || (got1 != 1 && got1 != 2) || (got2 != 1 && got2 != 2) {
			t.Fatalf("parallel getUser IDs = (%d, %d); want {1, 2}", got1, got2)
		}
		unblock()

		if err := <-done; err != nil {
			t.Fatal(err)
		}

		testutil.AssertEqual(t, counted.writes.Load()-writesBefore, int64(1))

		suppressedVal, err := p0.Value()
		if err != nil || suppressedVal != nil {
			t.Fatalf("p0.Value() = (%v, %v); want (nil, nil)", suppressedVal, err)
		}
		u1, err := p1.Value()
		if err != nil || u1.Name != "Alice" {
			t.Fatalf("p1.Value() = (%+v, %v)", u1, err)
		}
		note, err := p3.Value()
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, note, "Alice:ops:Alice")
	})
}

func TestPipelineGenericsSumsAndOptionals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{})
		c := connect(t, s, ClientOptions{Pipelines: true})

		p := c.Pipeline()
		page1 := p.Call(rpcs.listPage, None[string]())
		page2 := p.CallOps(rpcs.listPage, []PipelineOp{
			SpliceOp(page1.Step(), []PathSegment{FieldPath("nextCursor")}, plugimpl.OptionalType(plugimpl.NamedType("Cursor"))),
		})
		level := p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(page1.Step(), []PathSegment{FieldPath("items"), IndexPath(0), FieldPath("role"), FieldPath("level")}, plugimpl.PrimitiveType("u32")),
		})
		badRole := p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(page2.Step(), []PathSegment{FieldPath("items"), IndexPath(0), FieldPath("role"), FieldPath("level")}, plugimpl.PrimitiveType("u32")),
		})
		badNil := p.CallOps(rpcs.saveNote, []PipelineOp{
			SpliceOp(page2.Step(), []PathSegment{FieldPath("nextCursor")}, plugimpl.PrimitiveType("string")),
			LiteralOp([]byte{0}),
		})

		if err := p.Do(t.Context()); err != nil {
			t.Fatal(err)
		}

		p2Val, err := page2.Value()
		if err != nil || len(p2Val.Items) != 1 || p2Val.Items[0].Name != "Bob" {
			t.Fatalf("page2 = (%+v, %v)", p2Val, err)
		}
		lvl, err := level.Value()
		if err != nil || lvl != 7 {
			t.Fatalf("level = (%d, %v); want 7", lvl, err)
		}
		_, err = badRole.Value()
		checkError(t, err, ErrorPipeline, `no field "level"`)
		_, err = badNil.Value()
		checkError(t, err, ErrorPipeline, "got nil")

		got, err := c.Call(t.Context(), rpcs.echoU32, 99)
		if err != nil || got != 99 {
			t.Fatalf("post-error call = (%d, %v)", got, err)
		}
	})
}

func TestPipelineNestedRecordLengthAndErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var saveCalls atomic.Int32
		s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{
			saveNote: func(_ context.Context, req saveNoteReq) (string, error) {
				saveCalls.Add(1)
				a, _ := req.Author.Value()
				return fmt.Sprintf("%s:%s", req.Title, a.Name), nil
			},
		})
		c := connect(t, s, ClientOptions{Pipelines: true})

		p := c.Pipeline()
		u1 := p.Call(rpcs.getUser, 1)
		longName := strings.Repeat("x", 200) // forces multi-byte record body length varint
		titleBytes, _ := plugimpl.Encode(plugimpl.StringCodec, longName, DefaultMaxListElements)
		var roleGuest []byte
		roleGuest = binary.LittleEndian.AppendUint32(roleGuest, pipeCtorGuest)
		roleGuest = append(roleGuest, 0) // empty guest body

		nested := p.CallOps(rpcs.saveNote, []PipelineOp{
			LiteralOp(titleBytes),
			LiteralOp([]byte{0}), // empty meta map
			LiteralOp([]byte{1}), // author present
			BeginLengthOp(),
			SpliceOp(u1.Step(), []PathSegment{FieldPath("id")}, plugimpl.NamedType("UserID")),
			LiteralOp(titleBytes), // dynamic/long name inside nested record
			LiteralOp([]byte{0}),  // empty tags
			LiteralOp(roleGuest),
			EndLengthOp(),
		})

		missing := p.Call(rpcs.getUser, 999)
		skipped := p.CallOps(rpcs.saveNote, []PipelineOp{
			SpliceOp(missing.Step(), []PathSegment{FieldPath("name")}, plugimpl.PrimitiveType("string")),
			LiteralOp([]byte{0}),
		})

		badNewtype := p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(u1.Step(), []PathSegment{FieldPath("id")}, plugimpl.NamedType("OtherID")),
		})

		if err := p.Do(t.Context()); err != nil {
			t.Fatal(err)
		}

		gotNested, err := nested.Value()
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, gotNested, longName+":"+longName)
		testutil.AssertEqual(t, saveCalls.Load(), int32(1))

		_, err = missing.Value()
		if nf, ok := errors.AsType[*pipeNotFound](err); !ok || nf.ID != 999 {
			t.Fatalf("missing err = %v; want NotFound(999)", err)
		}
		_, err = skipped.Value()
		checkError(t, err, ErrorDependencyFailed, "dependency step")

		_, err = badNewtype.Value()
		checkError(t, err, ErrorPipeline, "expected OtherID, got UserID")
	})
}

func TestPipelineMaxConcurrentCallsNoDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, rpcs := newPipelineTestServer(t, ServerOptions{
			Limits: Limits{MaxConcurrentCalls: 1},
		}, pipeHandlers{})
		c := connect(t, s, ClientOptions{Pipelines: true})

		p := c.Pipeline()
		prev := p.Call(rpcs.echoU32, 42)
		for range 4 {
			prev = p.CallOps(rpcs.echoU32, []PipelineOp{
				SpliceOp(prev.Step(), nil, plugimpl.PrimitiveType("u32")),
			})
		}
		if err := p.Do(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := prev.Value()
		if err != nil || got != 42 {
			t.Fatalf("got (%d, %v); want 42", got, err)
		}
	})
}

func TestPipelineCancellationAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			started  = make(chan struct{})
			canceled = make(chan struct{})
		)
		s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{
			echoU32: func(ctx context.Context, n uint32) (uint32, error) {
				close(started)
				<-ctx.Done()
				close(canceled)
				return 0, ctx.Err()
			},
		})
		c := connect(t, s, ClientOptions{Pipelines: true})

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		p := c.Pipeline()
		p0 := p.Call(rpcs.echoU32, 1)
		_ = p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(p0.Step(), nil, plugimpl.PrimitiveType("u32")),
		})

		done := make(chan error, 1)
		go func() { done <- p.Do(ctx) }()

		<-started
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Do() = %v; want context.Canceled", err)
		}
		<-canceled

		got, err := c.Call(t.Context(), rpcs.getUser, 1)
		if err != nil || got.Name != "Alice" {
			t.Fatalf("post-cancel call = (%+v, %v)", got, err)
		}
	})
}

func TestPipelineClientFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{})
		c := connect(t, s, ClientOptions{})
		testutil.AssertEqual(t, c.SupportsPipelines(), false)

		p := c.Pipeline()
		p0 := p.Call(rpcs.listUsers, 10)
		p0.SuppressResponse()
		p1 := p.CallOps(rpcs.getUser, []PipelineOp{
			SpliceOp(p0.Step(), []PathSegment{IndexPath(0), FieldPath("id")}, plugimpl.NamedType("UserID")),
		})
		bad := p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(p0.Step(), []PathSegment{IndexPath(99)}, plugimpl.PrimitiveType("u32")),
		})
		skipped := p.CallOps(rpcs.echoU32, []PipelineOp{
			SpliceOp(bad.Step(), nil, plugimpl.PrimitiveType("u32")),
		})
		independent := p.Call(rpcs.echoU32, 42)
		if err := p.Do(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, err := bad.Value()
		checkError(t, err, ErrorPipeline, "list index out of range")
		_, err = skipped.Value()
		checkError(t, err, ErrorDependencyFailed, fmt.Sprintf("dependency step %d failed", bad.Step()))
		if got, err := independent.Value(); err != nil || got != 42 {
			t.Fatalf("independent call = (%d, %v)", got, err)
		}
		u, err := p1.Value()
		if err != nil || u.Name != "Alice" {
			t.Fatalf("fallback p1 = (%+v, %v)", u, err)
		}
	})
}

func TestPipelineRejectedFrames(t *testing.T) {
	// Declare a large op count without supplying the ops.
	oversized := binary.LittleEndian.AppendUint32([]byte{1, 2}, pipeMethodEchoU32)
	oversized = binary.AppendUvarint(append(oversized, 0), 100_000)

	ops := []PipelineOp{LiteralOp(nil), LiteralOp(nil), LiteralOp(nil)}
	cumulative, err := encodePipelinePayload([]pipelineStepSpec{
		{requestID: 2, methodID: pipeMethodEchoU32, ops: ops},
		{requestID: 3, methodID: pipeMethodEchoU32, ops: ops},
	}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encodePipelinePayload([]pipelineStepSpec{
		{requestID: 2, methodID: pipeMethodTakeRaw},
	}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		negotiated bool
		payload    []byte
		want       string
	}{
		"unnegotiated":         {false, []byte{1}, "pipeline frame was not negotiated"},
		"raw method":           {true, raw, "raw method cannot be called in a pipeline"},
		"single step op limit": {true, oversized, "pipeline op count exceeds maximum 5"},
		"cumulative op limit":  {true, cumulative, "pipeline op count exceeds maximum 5"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := newPipelineTestServer(t, ServerOptions{
					Limits: Limits{MaxPipelineOps: 5},
				}, pipeHandlers{})
				conn, peer := net.Pipe()
				defer peer.Close()
				done := make(chan error, 1)
				go func() { done <- s.ServeConn(t.Context(), conn) }()

				if _, _, err := clientHandshake(t.Context(), peer, s.Schema(), false, false, tc.negotiated); err != nil {
					t.Fatal(err)
				}
				f := newFramer(peer, peer, s.Limits(), false)
				if _, err := f.writeFrame(frame{kind: framePipeline, requestID: 1, payload: tc.payload}); err != nil {
					t.Fatal(err)
				}
				fr, err := f.readFrame()
				if err != nil {
					t.Fatal(err)
				}
				testutil.AssertEqual(t, fr.kind, frameProtocolError)
				testutil.AssertEqual(t, ErrorCode(fr.code), ErrorBadRequest)
				testutil.AssertEqual(t, string(fr.payload), tc.want)
				if err := <-done; err == nil {
					t.Fatal("expected ServeConn error")
				}
			})
		})
	}
}

func TestPipelineSecurityAndLimits(t *testing.T) {
	t.Run("amplification bounded by MaxFrameSize", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, rpcs := newPipelineTestServer(t, ServerOptions{
				Limits: Limits{MaxFrameSize: 512},
			}, pipeHandlers{
				getUser: func(_ context.Context, id int64) (pipeUser, error) {
					return pipeUser{ID: id, Name: strings.Repeat("a", 200), Role: &pipeGuest{}}, nil
				},
			})
			c := connect(t, s, ClientOptions{
				Pipelines: true,
				Limits:    Limits{MaxFrameSize: 512},
			})

			p := c.Pipeline()
			u := p.Call(rpcs.getUser, 1)
			// A title and two map entries exceed the frame limit after splicing.
			name := SpliceOp(u.Step(), []PathSegment{FieldPath("name")}, plugimpl.PrimitiveType("string"))
			ops := []PipelineOp{name, LiteralOp([]byte{2}), name, name, name, name}
			amp := p.CallOps(rpcs.saveNote, ops)
			if err := p.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, err := amp.Value()
			checkError(t, err, ErrorPipeline, "exceeds maximum frame size")
		})
	})

	t.Run("early intermediate release bounds retained memory", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			bigName := strings.Repeat("a", 200)
			s, rpcs := newPipelineTestServer(t, ServerOptions{
				// Two responses fit. The full chain would exceed this limit.
				Limits: Limits{MaxPipelineRetainedBytes: 600},
			}, pipeHandlers{
				getUser: func(_ context.Context, id int64) (pipeUser, error) {
					return pipeUser{ID: id, Name: bigName, Role: &pipeGuest{}}, nil
				},
			})
			c := connect(t, s, ClientOptions{Pipelines: true})

			p := c.Pipeline()
			prev := p.Call(rpcs.getUser, 1)
			prev.SuppressResponse()
			for range 9 {
				prev = p.CallOps(rpcs.getUser, []PipelineOp{
					SpliceOp(prev.Step(), []PathSegment{FieldPath("id")}, plugimpl.NamedType("UserID")),
				})
				prev.SuppressResponse()
			}
			last := p.CallOps(rpcs.getUser, []PipelineOp{
				SpliceOp(prev.Step(), []PathSegment{FieldPath("id")}, plugimpl.NamedType("UserID")),
			})
			if err := p.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := last.Value()
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, got.ID, int64(1))
			testutil.AssertEqual(t, got.Name, bigName)
		})
	})

	t.Run("retained bytes limit fails dependents without closing connection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			bigName := strings.Repeat("b", 200)
			s, rpcs := newPipelineTestServer(t, ServerOptions{
				// Only one of the two responses fits.
				Limits: Limits{MaxPipelineRetainedBytes: 300},
			}, pipeHandlers{
				getUser: func(_ context.Context, id int64) (pipeUser, error) {
					return pipeUser{ID: id, Name: bigName, Role: &pipeGuest{}}, nil
				},
			})
			c := connect(t, s, ClientOptions{Pipelines: true})

			p := c.Pipeline()
			u1 := p.Call(rpcs.getUser, 1)
			u2 := p.Call(rpcs.getUser, 2)
			teamKey, _ := plugimpl.Encode(plugimpl.StringCodec, "team", DefaultMaxListElements)
			mapPrefix := append([]byte{1}, teamKey...)
			fanIn := p.CallOps(rpcs.saveNote, []PipelineOp{
				SpliceOp(u1.Step(), []PathSegment{FieldPath("name")}, plugimpl.PrimitiveType("string")),
				LiteralOp(mapPrefix),
				SpliceOp(u2.Step(), []PathSegment{FieldPath("name")}, plugimpl.PrimitiveType("string")),
			})
			if err := p.Do(t.Context()); err != nil {
				t.Fatal(err)
			}

			if _, err := u1.Value(); err != nil {
				t.Fatalf("u1 err = %v", err)
			}
			if _, err := u2.Value(); err != nil {
				t.Fatalf("u2 err = %v", err)
			}
			_, err := fanIn.Value()
			checkError(t, err, ErrorPipeline, "retained response bytes exceed maximum")

			got, err := c.Call(t.Context(), rpcs.echoU32, 7)
			if err != nil || got != 7 {
				t.Fatalf("post-limit call = (%d, %v)", got, err)
			}
		})
	})

	t.Run("max concurrent pipelines enforced", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var (
				started = make(chan struct{})
				release = make(chan struct{})
				unblock = sync.OnceFunc(func() { close(release) })
			)
			defer unblock()

			s, rpcs := newPipelineTestServer(t, ServerOptions{
				Limits: Limits{
					MaxConcurrentCalls:     4,
					MaxConcurrentPipelines: 1,
				},
			}, pipeHandlers{
				echoU32: func(_ context.Context, n uint32) (uint32, error) {
					if n == 1 {
						close(started)
						<-release
					}
					return n, nil
				},
			})
			c := connect(t, s, ClientOptions{Pipelines: true})

			p1 := c.Pipeline()
			r1 := p1.Call(rpcs.echoU32, 1)
			done1 := make(chan error, 1)
			go func() { done1 <- p1.Do(t.Context()) }()
			<-started

			// Second concurrent pipeline is rejected while regular unary calls still have capacity.
			p2 := c.Pipeline()
			r2a := p2.Call(rpcs.echoU32, 2)
			r2b := p2.Call(rpcs.echoU32, 3)
			if err := p2.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, err := r2a.Value()
			checkError(t, err, ErrorInternal, "maximum concurrent pipelines reached")
			_, err = r2b.Value()
			checkError(t, err, ErrorInternal, "maximum concurrent pipelines reached")

			got, err := c.Call(t.Context(), rpcs.echoU32, 42)
			if err != nil || got != 42 {
				t.Fatalf("unary call = (%d, %v); want 42", got, err)
			}

			unblock()
			if err := <-done1; err != nil {
				t.Fatal(err)
			}
			got1, err := r1.Value()
			if err != nil || got1 != 1 {
				t.Fatalf("p1 = (%d, %v); want 1", got1, err)
			}
			// Wait for servePipeline to finish cleanup and release its pipeline slot.
			synctest.Wait()

			p3 := c.Pipeline()
			r3 := p3.Call(rpcs.echoU32, 9)
			if err := p3.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			got3, err := r3.Value()
			if err != nil || got3 != 9 {
				t.Fatalf("p3 = (%d, %v); want 9", got3, err)
			}
		})
	})
}

func TestPipelineNoDuplicateStepExecution(t *testing.T) {
	var totalCalls atomic.Int64
	s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{
		echoU32: func(_ context.Context, n uint32) (uint32, error) {
			totalCalls.Add(1)
			return n, nil
		},
	})
	c := connect(t, s, ClientOptions{Pipelines: true})

	// Race the first completed step against the loop that schedules independent steps.
	const iterations = 100
	const dependents = 10
	for range iterations {
		before := totalCalls.Load()
		p := c.Pipeline()
		root := p.Call(rpcs.echoU32, 7)
		outs := make([]*Promise[uint32], dependents)
		for i := range dependents {
			outs[i] = p.CallOps(rpcs.echoU32, []PipelineOp{
				SpliceOp(root.Step(), nil, plugimpl.PrimitiveType("u32")),
			})
		}
		indep := p.Call(rpcs.echoU32, 9)
		if err := p.Do(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i, out := range outs {
			got, err := out.Value()
			if err != nil || got != 7 {
				t.Fatalf("dependent %d = (%d, %v); want 7", i, got, err)
			}
		}
		gotIndep, err := indep.Value()
		if err != nil || gotIndep != 9 {
			t.Fatalf("indep = (%d, %v); want 9", gotIndep, err)
		}
		testutil.AssertEqual(t, totalCalls.Load()-before, int64(1+dependents+1))
	}
}

func TestPipelineIndividualStepCancellation(t *testing.T) {
	t.Run("cancel running step preserves independent siblings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var (
				step0Started  = make(chan struct{})
				step0Canceled = make(chan struct{})
				step2Started  = make(chan struct{})
				releaseStep2  = make(chan struct{})
				releaseReuse  = make(chan struct{})
				unblockStep2  = sync.OnceFunc(func() { close(releaseStep2) })
				step2Seen     atomic.Bool
			)
			defer unblockStep2()

			s, _ := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{
				echoU32: func(ctx context.Context, n uint32) (uint32, error) {
					switch n {
					case 10:
						close(step0Started)
						<-ctx.Done()
						close(step0Canceled)
						return 0, ctx.Err()
					case 20:
						if step2Seen.Swap(true) {
							return n, nil
						}
						close(step2Started)
						select {
						case <-releaseStep2:
						case <-ctx.Done():
							return 0, ctx.Err()
						}
					case 99:
						select {
						case <-releaseReuse:
						case <-ctx.Done():
							return 0, ctx.Err()
						}
					}
					return n, nil
				},
			})

			peer := serveConn(t, s)
			if _, _, err := clientHandshake(t.Context(), peer, s.Schema(), false, false, true); err != nil {
				t.Fatal(err)
			}
			f := newFramer(peer, peer, s.Limits(), false)

			arg10, _ := plugimpl.Encode(plugimpl.U32Codec, uint32(10), DefaultMaxListElements)
			arg20, _ := plugimpl.Encode(plugimpl.U32Codec, uint32(20), DefaultMaxListElements)
			payload, err := encodePipelinePayload([]pipelineStepSpec{
				{requestID: 10, methodID: pipeMethodEchoU32, ops: []PipelineOp{LiteralOp(arg10)}},
				{requestID: 11, methodID: pipeMethodEchoU32, ops: []PipelineOp{SpliceOp(0, nil, plugimpl.PrimitiveType("u32"))}},
				{requestID: 12, methodID: pipeMethodEchoU32, ops: []PipelineOp{LiteralOp(arg20)}},
				{requestID: 13, methodID: pipeMethodEchoU32, ops: []PipelineOp{SpliceOp(2, nil, plugimpl.PrimitiveType("u32"))}},
			}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.writeFrame(frame{kind: framePipeline, requestID: 1, payload: payload}); err != nil {
				t.Fatal(err)
			}

			<-step0Started
			<-step2Started

			// Cancel step 0 (ID 10) and leave its sibling running.
			if err := f.writeCancel(10); err != nil {
				t.Fatal(err)
			}
			<-step0Canceled

			fr, err := f.readFrame()
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, fr.requestID, uint64(11))
			testutil.AssertEqual(t, fr.kind, frameProtocolError)
			testutil.AssertEqual(t, ErrorCode(fr.code), ErrorDependencyFailed)

			// Reuse the canceled ID while the sibling branch is still running.
			arg99, _ := plugimpl.Encode(plugimpl.U32Codec, uint32(99), DefaultMaxListElements)
			if err := f.writeRequest(10, pipeMethodEchoU32, arg99); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()

			unblockStep2()
			got := make(map[uint64]uint32, 2)
			for range 2 {
				fr, err := f.readFrame()
				if err != nil {
					t.Fatal(err)
				}
				testutil.AssertEqual(t, fr.kind, frameResponse)
				val, err := plugimpl.Decode(plugimpl.U32Codec, fr.payload, DefaultMaxListElements, DefaultMaxDecodeBytes)
				if err != nil {
					t.Fatal(err)
				}
				got[fr.requestID] = val
			}
			testutil.AssertEqual(t, got[12], uint32(20))
			testutil.AssertEqual(t, got[13], uint32(20))

			// Cleaning up the pipeline must leave the new request alone.
			synctest.Wait()
			close(releaseReuse)
			fr, err = f.readFrame()
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, fr.requestID, uint64(10))
			testutil.AssertEqual(t, fr.kind, frameResponse)
			val, err := plugimpl.Decode(plugimpl.U32Codec, fr.payload, DefaultMaxListElements, DefaultMaxDecodeBytes)
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, val, uint32(99))
		})
	})

	t.Run("cancel pending dependent step skips execution", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var (
				step0Started = make(chan struct{})
				releaseStep0 = make(chan struct{})
				unblockStep0 = sync.OnceFunc(func() { close(releaseStep0) })
				calls        atomic.Int32
			)
			defer unblockStep0()

			s, _ := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{
				echoU32: func(_ context.Context, n uint32) (uint32, error) {
					calls.Add(1)
					if n == 20 {
						close(step0Started)
						<-releaseStep0
					}
					return n, nil
				},
			})

			peer := serveConn(t, s)
			if _, _, err := clientHandshake(t.Context(), peer, s.Schema(), false, false, true); err != nil {
				t.Fatal(err)
			}
			f := newFramer(peer, peer, s.Limits(), false)

			arg20, _ := plugimpl.Encode(plugimpl.U32Codec, uint32(20), DefaultMaxListElements)
			payload, err := encodePipelinePayload([]pipelineStepSpec{
				{requestID: 20, methodID: pipeMethodEchoU32, ops: []PipelineOp{LiteralOp(arg20)}},
				{requestID: 21, methodID: pipeMethodEchoU32, ops: []PipelineOp{SpliceOp(0, nil, plugimpl.PrimitiveType("u32"))}},
				{requestID: 22, methodID: pipeMethodEchoU32, ops: []PipelineOp{SpliceOp(1, nil, plugimpl.PrimitiveType("u32"))}},
			}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.writeFrame(frame{kind: framePipeline, requestID: 1, payload: payload}); err != nil {
				t.Fatal(err)
			}

			<-step0Started
			// Cancel step 1 (ID 21) while step 0 is still running.
			if err := f.writeCancel(21); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			unblockStep0()

			frames := make(map[uint64]frame, 2)
			for range 2 {
				fr, err := f.readFrame()
				if err != nil {
					t.Fatal(err)
				}
				frames[fr.requestID] = fr
			}
			testutil.AssertEqual(t, frames[20].kind, frameResponse)
			testutil.AssertEqual(t, frames[22].kind, frameProtocolError)
			testutil.AssertEqual(t, ErrorCode(frames[22].code), ErrorDependencyFailed)
			testutil.AssertEqual(t, calls.Load(), int32(1))

			arg77, _ := plugimpl.Encode(plugimpl.U32Codec, uint32(77), DefaultMaxListElements)
			if err := f.writeRequest(21, pipeMethodEchoU32, arg77); err != nil {
				t.Fatal(err)
			}
			fr, err := f.readFrame()
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, fr.requestID, uint64(21))
			testutil.AssertEqual(t, fr.kind, frameResponse)
		})
	})
}

func FuzzDecodePipelinePayload(f *testing.F) {
	payload, _ := encodePipelinePayload([]pipelineStepSpec{
		{
			requestID: 2,
			methodID:  pipeMethodListUsers,
			ops:       []PipelineOp{LiteralOp([]byte{10})},
		},
		{
			requestID: 3,
			methodID:  pipeMethodGetUser,
			ops: []PipelineOp{
				SpliceOp(0, []PathSegment{IndexPath(0), FieldPath("id")}, plugimpl.NamedType("UserID")),
			},
		},
	}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
	f.Add(payload)
	f.Fuzz(func(t *testing.T, data []byte) {
		steps, err := decodePipelinePayload(data, DefaultMaxPipelineSteps, DefaultMaxPipelineOps)
		if err != nil {
			return
		}
		if len(steps) == 0 || len(steps) > int(DefaultMaxPipelineSteps) {
			t.Fatalf("unexpected step count %d", len(steps))
		}
		_, _ = encodePipelinePayload(steps, DefaultMaxFrameSize, DefaultMaxPipelineOps)
	})
}

func TestExtractWireValueBounds(t *testing.T) {
	sch := pipelineTestSchema()
	_, _, err := extractWireValue(sch, plugimpl.ListType(plugimpl.PrimitiveType("bool")), []byte{2, 3, 1}, []PathSegment{IndexPath(1)}, Limits{MaxListElements: 2})
	if err == nil || !strings.Contains(err.Error(), "invalid boolean tag 3") {
		t.Fatalf("skipped invalid list element, error = %v", err)
	}
	_, _, err = extractWireValue(sch, plugimpl.NamedType("User"), []byte{50, 1, 2}, []PathSegment{FieldPath("name")}, Limits{MaxListElements: 10})
	if err == nil {
		t.Fatal("expected error on truncated record")
	}
	mapBytes, err := plugimpl.Encode(plugimpl.MapCodec(plugimpl.StringCodec, plugimpl.StringCodec), map[string]string{"a": "1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	missingKey, _ := plugimpl.Encode(plugimpl.StringCodec, "b", 10)
	_, _, err = extractWireValue(sch, plugimpl.MapType(plugimpl.PrimitiveType("string"), plugimpl.PrimitiveType("string")), mapBytes, []PathSegment{MapKeyPath(missingKey)}, Limits{MaxListElements: 10})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing map key err = %v; want not found", err)
	}
}

func TestPipelineRejectionAndSizeLimit(t *testing.T) {
	t.Run("server rejects pipeline frame", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, rpcs := newPipelineTestServer(t, ServerOptions{
				Limits: Limits{MaxPipelineSteps: 1},
			}, pipeHandlers{})
			conn, peer := net.Pipe()
			served := make(chan error, 1)
			go func() { served <- s.ServeConn(t.Context(), conn) }()
			c, err := NewClient(t.Context(), peer, s.Schema(), ClientOptions{Pipelines: true})
			if err != nil {
				peer.Close()
				t.Fatal(err)
			}
			defer func() {
				c.Close()
				<-served
			}()

			p := c.Pipeline()
			p.Call(rpcs.echoU32, 1)
			p.Call(rpcs.echoU32, 2)
			err = p.Do(t.Context())
			checkError(t, err, ErrorBadRequest, "out of range")
		})
	})

	t.Run("oversized pipeline keeps connection open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, rpcs := newPipelineTestServer(t, ServerOptions{}, pipeHandlers{})
			req := saveNoteReq{Title: strings.Repeat("x", 20)}
			reqPayload, err := plugimpl.Encode(rpcs.saveNote.Request(), req, DefaultMaxListElements)
			if err != nil {
				t.Fatal(err)
			}
			wirePayload, err := encodePipelinePayload([]pipelineStepSpec{{
				requestID: 2,
				methodID:  rpcs.saveNote.ID(),
				ops:       []PipelineOp{LiteralOp(reqPayload)},
			}}, DefaultMaxFrameSize, DefaultMaxPipelineOps)
			if err != nil {
				t.Fatal(err)
			}

			// Allow the payload alone to fit, while header (2 bytes) + payload exceeds MaxFrameSize.
			c := connect(t, s, ClientOptions{
				Pipelines: true,
				Limits:    Limits{MaxFrameSize: uint32(len(wirePayload) + 1)},
			})

			p := c.Pipeline()
			p.Call(rpcs.saveNote, req)
			if err := p.Do(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
				t.Fatalf("Do() = %v; want size limit error", err)
			}
			testutil.AssertEqual(t, c.Err(), nil)

			got, err := c.Call(t.Context(), rpcs.echoU32, 7)
			if err != nil {
				t.Fatalf("Call() after oversized pipeline: %v", err)
			}
			testutil.AssertEqual(t, got, uint32(7))
		})
	})
}
