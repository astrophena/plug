// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import "go.astrophena.name/plug/plugimpl"

// TypeKind classifies a schema type.
type TypeKind = plugimpl.TypeKind

const (
	// TypeNewtype is a distinct scalar type.
	TypeNewtype = plugimpl.TypeNewtype
	// TypeRecord is a positional record.
	TypeRecord = plugimpl.TypeRecord
	// TypeSum is a constructor union.
	TypeSum = plugimpl.TypeSum
)

// Schema describes a Plug service.
type Schema = plugimpl.Schema

// Type describes a named schema type.
type Type = plugimpl.Type

// Constructor describes a record or sum constructor.
type Constructor = plugimpl.Constructor

// TypeExprKind classifies a type expression.
type TypeExprKind = plugimpl.TypeExprKind

const (
	TypeExprPrimitive = plugimpl.TypeExprPrimitive
	TypeExprNamed     = plugimpl.TypeExprNamed
	TypeExprList      = plugimpl.TypeExprList
	TypeExprMap       = plugimpl.TypeExprMap
	TypeExprTypeParam = plugimpl.TypeExprTypeParam
)

// TypeExpr describes a schema type expression.
type TypeExpr = plugimpl.TypeExpr

// Field describes a request or constructor field.
type Field = plugimpl.Field

// Method describes an RPC method.
type Method = plugimpl.Method

// Category groups schema types and methods.
type Category = plugimpl.Category

// Permission describes a permission.
type Permission = plugimpl.Permission

// HTTPBinding describes an HTTP route declared by a method.
type HTTPBinding = plugimpl.HTTPBinding

// RemoteSchema describes a peer's schema.
type RemoteSchema = plugimpl.RemoteSchema
