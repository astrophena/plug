// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// DefaultMaxFrameSize is the default frame size limit in bytes.
const DefaultMaxFrameSize uint32 = 16 << 20

// TypeKind classifies a schema type.
type TypeKind uint8

const (
	// TypeNewtype is a distinct scalar type.
	TypeNewtype TypeKind = iota + 1
	// TypeRecord is a positional record.
	TypeRecord
	// TypeSum is a constructor union.
	TypeSum
)

func (k TypeKind) String() string {
	switch k {
	case TypeNewtype:
		return "newtype"
	case TypeRecord:
		return "record"
	case TypeSum:
		return "sum"
	default:
		return fmt.Sprintf("typeKind(%d)", uint8(k))
	}
}

// Schema describes a Plug service.
type Schema struct {
	// Package names the schema and generated Go package.
	Package string
	// Major is the schema's major version.
	Major uint16
	// Family identifies Package and Major independently of additive changes.
	Family        [32]byte
	Documentation string
	// Fingerprint identifies the wire schema.
	Fingerprint [32]byte
	// Source is the formatted schema returned by inspection.
	Source      string
	Permissions []Permission
	Types       []Type
	Categories  []Category
	Methods     []Method
}

// FamilyFingerprint hashes the package name and major version.
func FamilyFingerprint(packageName string, major uint16) [32]byte {
	return sha256.Sum256([]byte(packageName + "\x00" + strconv.FormatUint(uint64(major), 10)))
}

// Type describes a named schema type.
type Type struct {
	Name          string
	Documentation string
	Kind          TypeKind
	// Underlying names the primitive used by a newtype.
	Underlying string
	// Error reports whether this is an error type.
	Error bool
	// Constructors lists record or sum constructors.
	Constructors []Constructor
}

// Constructor describes a record or sum constructor.
type Constructor struct {
	Name          string
	Documentation string
	// ID is the constructor's wire CRC32.
	ID uint32
	// Fields lists positional constructor fields.
	Fields []Field
	// HTTPStatus is the HTTP response status for this declared error.
	HTTPStatus int
}

// TypeExprKind classifies a type expression.
type TypeExprKind uint8

const (
	TypeExprPrimitive TypeExprKind = iota + 1
	TypeExprNamed
	TypeExprList
)

func (k TypeExprKind) String() string {
	switch k {
	case TypeExprPrimitive:
		return "primitive"
	case TypeExprNamed:
		return "named"
	case TypeExprList:
		return "list"
	default:
		return fmt.Sprintf("kind(%d)", uint8(k))
	}
}

// TypeExpr describes a schema type expression.
type TypeExpr struct {
	Kind     TypeExprKind
	Name     string
	Element  *TypeExpr
	Optional bool
}

// PrimitiveType returns a primitive [TypeExpr].
func PrimitiveType(name string) TypeExpr { return TypeExpr{Kind: TypeExprPrimitive, Name: name} }

// NamedType returns a named [TypeExpr].
func NamedType(name string) TypeExpr { return TypeExpr{Kind: TypeExprNamed, Name: name} }

// ListType returns a list [TypeExpr] with the given element type.
func ListType(element TypeExpr) TypeExpr { return TypeExpr{Kind: TypeExprList, Element: &element} }

// OptionalType returns the optional form of expr.
func OptionalType(expr TypeExpr) TypeExpr {
	expr.Optional = true
	return expr
}

// String formats t in schema syntax.
func (t TypeExpr) String() string {
	var base string
	switch t.Kind {
	case TypeExprList:
		if t.Element != nil {
			base = "list<" + t.Element.String() + ">"
		} else {
			base = "list<>"
		}
	default:
		base = t.Name
	}
	if t.Optional {
		return base + "?"
	}
	return base
}

// Field describes a request or constructor field.
type Field struct {
	Name          string
	Documentation string
	Type          TypeExpr
}

// Method describes an RPC method.
type Method struct {
	Name          string
	Documentation string
	// ID is the method's wire CRC32.
	ID uint32
	// Fields lists positional request fields.
	Fields   []Field
	Response TypeExpr
	// Error names the declared error type, if any.
	Error string
	// Public reports whether anonymous callers may call the method.
	Public bool
	// Permission is required to call a private method.
	Permission string
	HTTP       []HTTPBinding
}

// Category groups schema types and methods for documentation.
// Categories do not affect wire IDs or fingerprints.
type Category struct {
	Name          string
	Documentation string
	Types         []string
	Methods       []string
}

// CopySchema returns an independent copy of schema.
func CopySchema(schema *Schema) *Schema {
	if schema == nil {
		return nil
	}

	cp := *schema
	cp.Permissions = slices.Clone(schema.Permissions)
	cp.Categories = slices.Clone(schema.Categories)
	for i := range cp.Categories {
		cp.Categories[i].Types = slices.Clone(cp.Categories[i].Types)
		cp.Categories[i].Methods = slices.Clone(cp.Categories[i].Methods)
	}
	cp.Methods = slices.Clone(schema.Methods)
	for i := range cp.Methods {
		cp.Methods[i].Fields = copyFields(cp.Methods[i].Fields)
		cp.Methods[i].Response = copyTypeExpr(cp.Methods[i].Response)
		cp.Methods[i].HTTP = slices.Clone(cp.Methods[i].HTTP)
	}
	cp.Types = slices.Clone(schema.Types)
	for i := range cp.Types {
		cp.Types[i].Constructors = slices.Clone(cp.Types[i].Constructors)
		for j := range cp.Types[i].Constructors {
			c := &cp.Types[i].Constructors[j]
			c.Fields = copyFields(c.Fields)
		}
	}
	return &cp
}

func copyFields(fields []Field) []Field {
	fields = slices.Clone(fields)
	for i := range fields {
		fields[i].Type = copyTypeExpr(fields[i].Type)
	}
	return fields
}

func copyTypeExpr(expr TypeExpr) TypeExpr {
	if expr.Element != nil {
		element := copyTypeExpr(*expr.Element)
		expr.Element = &element
	}
	return expr
}

// ValidateSchema checks identity, access metadata, and schema size.
func ValidateSchema(schema *Schema) error {
	if schema == nil {
		return fmt.Errorf("plug: schema is nil")
	}
	if schema.Package == "" {
		return fmt.Errorf("plug: schema package is empty")
	}
	if schema.Major == 0 {
		return fmt.Errorf("plug: schema major version is zero")
	}
	if expected := FamilyFingerprint(schema.Package, schema.Major); schema.Family != expected {
		return fmt.Errorf("plug: schema family does not match package %s version %d", schema.Package, schema.Major)
	}
	if schema.Source == "" {
		return fmt.Errorf("plug: schema source is empty")
	}
	if !utf8.ValidString(schema.Source) {
		return fmt.Errorf("plug: schema source is not UTF-8")
	}
	if uint64(len(schema.Source)) > uint64(DefaultMaxFrameSize) {
		return fmt.Errorf("plug: schema source has %d bytes; maximum is %d", len(schema.Source), DefaultMaxFrameSize)
	}
	permissions := make(map[string]bool, len(schema.Permissions))
	for _, permission := range schema.Permissions {
		if permission.Name == "" || permissions[permission.Name] {
			return fmt.Errorf("plug: schema contains an empty or duplicate permission %q", permission.Name)
		}
		permissions[permission.Name] = true
	}
	ids := make(map[uint32]string, len(schema.Methods))
	for _, method := range schema.Methods {
		if method.Name == "" {
			return fmt.Errorf("plug: schema contains a method without a name")
		}
		if previous, ok := ids[method.ID]; ok {
			return fmt.Errorf("plug: method ID 0x%08x is shared by %s and %s", method.ID, previous, method.Name)
		}
		if method.Public == (method.Permission != "") {
			return fmt.Errorf("plug: method %s has invalid access metadata", method.Name)
		}
		if method.Permission != "" && !permissions[method.Permission] {
			return fmt.Errorf("plug: method %s requires undeclared permission %s", method.Name, method.Permission)
		}
		if method.Response.Kind == TypeExprPrimitive && method.Response.Name == "raw" {
			if !MethodIsRaw(method) {
				return fmt.Errorf("plug: method %s has invalid raw response metadata", method.Name)
			}
			if len(method.HTTP) != 0 {
				return fmt.Errorf("plug: raw method %s cannot have an HTTP binding", method.Name)
			}
		}
		ids[method.ID] = method.Name
	}
	return nil
}

// LookupMethod returns the method with id.
func LookupMethod(schema *Schema, id uint32) (Method, bool) {
	if schema == nil {
		return Method{}, false
	}
	for _, method := range schema.Methods {
		if method.ID == id {
			return method, true
		}
	}
	return Method{}, false
}

// LookupConstructor returns the constructor with id.
func LookupConstructor(schema *Schema, id uint32) (Constructor, bool) {
	if schema == nil {
		return Constructor{}, false
	}
	for _, typ := range schema.Types {
		for _, constructor := range typ.Constructors {
			if constructor.ID == id {
				return constructor, true
			}
		}
	}
	return Constructor{}, false
}

// MethodIsRaw reports whether method transfers its connection to the handler.
func MethodIsRaw(method Method) bool {
	return method.Response.Kind == TypeExprPrimitive && method.Response.Name == "raw" && !method.Response.Optional && method.Response.Element == nil
}

// Permission describes a permission.
type Permission struct {
	// Name is the dotted permission identifier.
	Name          string
	Documentation string
}

// HTTPBinding describes an HTTP route declared by a method.
type HTTPBinding struct {
	// Verb is the uppercase HTTP method.
	Verb string
	// Path is the net/http ServeMux path pattern.
	Path string
}

// RemoteSchema describes a peer's schema.
type RemoteSchema struct {
	// Version is the peer's supported wire version.
	Version uint16
	// Family identifies the peer's package and major version.
	Family [32]byte
	// Fingerprint identifies the peer's wire schema.
	Fingerprint [32]byte
	// Source is the peer's formatted schema.
	Source string
}
