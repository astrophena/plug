// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import "context"

// Handler describes a generated method handler.
type Handler struct {
	ID        uint32
	Schema    *Schema
	Field     string
	Raw       bool
	Decode    func([]byte, uint32, uint64) (any, error)
	Handle    func(context.Context, any) (any, error)
	HandleRaw func(context.Context, any, any) error
	Encode    func(any, uint32) (*Encoder, error)
	Errors    ErrorCodec

	// Typed holds func(context.Context, Request) (Response, error) for local calls.
	Typed any
}

// NewHandler returns a typed framed handler.
func NewHandler[Request, Response any](
	rpc RPC[Request, Response],
	handler func(context.Context, Request) (Response, error),
	field string,
) Handler {
	h := Handler{
		ID:     rpc.ID(),
		Schema: rpc.Schema(),
		Field:  field,
		Decode: func(payload []byte, maxList uint32, maxBytes uint64) (any, error) {
			return Decode(rpc.Request(), payload, maxList, maxBytes)
		},
		Encode: func(response any, maxList uint32) (*Encoder, error) {
			return EncodePooled(rpc.Response(), response.(Response), maxList)
		},
		Errors: rpc.Errors(),
	}
	if handler != nil {
		h.Handle = func(ctx context.Context, request any) (any, error) {
			return handler(ctx, request.(Request))
		}
		h.Typed = handler
	}
	return h
}

// NewRawHandler returns a raw handler.
func NewRawHandler[Request, Stream any](
	rpc RawRPC[Request],
	handler func(context.Context, Request, Stream) error,
	field string,
) Handler {
	h := Handler{
		ID:     rpc.ID(),
		Schema: rpc.Schema(),
		Field:  field,
		Raw:    true,
		Decode: func(payload []byte, maxList uint32, maxBytes uint64) (any, error) {
			return Decode(rpc.Request(), payload, maxList, maxBytes)
		},
		Errors: rpc.Errors(),
	}
	if handler != nil {
		h.HandleRaw = func(ctx context.Context, request, stream any) error {
			return handler(ctx, request.(Request), stream.(Stream))
		}
	}
	return h
}
