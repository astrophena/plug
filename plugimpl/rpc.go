// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import "fmt"

type baseRPC[Request any] struct {
	schema  *Schema
	id      uint32
	request Codec[Request]
	errors  ErrorCodec
}

// Method returns the RPC's schema metadata.
func (r baseRPC[Request]) Method() Method {
	if method, ok := LookupMethod(r.schema, r.id); ok {
		return method
	}
	return Method{ID: r.id}
}

// Schema returns the RPC's schema.
func (r baseRPC[Request]) Schema() *Schema { return r.schema }

// ID returns the RPC's wire ID.
func (r baseRPC[Request]) ID() uint32 { return r.id }

// Request returns the RPC's request codec.
func (r baseRPC[Request]) Request() Codec[Request] { return r.request }

// Errors returns the RPC's declared-error codec.
func (r baseRPC[Request]) Errors() ErrorCodec { return r.errors }

// RPC describes a typed framed RPC.
type RPC[Request, Response any] struct {
	baseRPC[Request]
	response Codec[Response]
}

// RawRPC describes a raw RPC on a dedicated connection.
type RawRPC[Request any] struct {
	baseRPC[Request]
}

// NewRPC returns a typed framed RPC.
func NewRPC[Request, Response any](
	schema *Schema,
	id uint32,
	request Codec[Request],
	response Codec[Response],
	errors ErrorCodec,
) RPC[Request, Response] {
	return RPC[Request, Response]{
		baseRPC: baseRPC[Request]{
			schema:  schema,
			id:      id,
			request: request,
			errors:  errors,
		},
		response: response,
	}
}

// NewRawRPC returns a raw RPC.
func NewRawRPC[Request any](
	schema *Schema,
	id uint32,
	request Codec[Request],
	errors ErrorCodec,
) RawRPC[Request] {
	return RawRPC[Request]{
		baseRPC: baseRPC[Request]{
			schema:  schema,
			id:      id,
			request: request,
			errors:  errors,
		},
	}
}

// Response returns the RPC's response codec.
func (r RPC[Request, Response]) Response() Codec[Response] { return r.response }

// Validate checks that r belongs to schema and is framed.
func (r RPC[Request, Response]) Validate(schema *Schema) error {
	return ValidateMethod(r.schema, schema, r.id, false)
}

// Validate checks that r belongs to schema and is raw.
func (r RawRPC[Request]) Validate(schema *Schema) error {
	return ValidateMethod(r.schema, schema, r.id, true)
}

// ValidateMethod checks method ownership and response kind.
func ValidateMethod(owner, connection *Schema, id uint32, raw bool) error {
	_, err := ResolveMethod(owner, connection, id, raw)
	return err
}

// ResolveMethod checks ownership and response kind and returns a pointer
// to the method in the connection's schema.
func ResolveMethod(owner, connection *Schema, id uint32, raw bool) (*Method, error) {
	if owner == nil || connection == nil {
		return nil, fmt.Errorf("plug: method or connection schema is nil")
	}
	if owner.Family != connection.Family {
		return nil, fmt.Errorf("plug: method 0x%08x belongs to a different schema family", id)
	}
	info := findMethod(connection, id)
	if info == nil {
		return nil, fmt.Errorf("plug: method 0x%08x is absent from schema", id)
	}
	if raw == MethodIsRaw(*info) {
		return info, nil
	}
	if raw {
		return nil, fmt.Errorf("plug: method %s is not raw", info.Name)
	}
	return nil, fmt.Errorf("plug: method %s is raw", info.Name)
}
