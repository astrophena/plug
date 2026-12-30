// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
	TypeParams    []string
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
	TypeExprMap
	TypeExprTypeParam
)

func (k TypeExprKind) String() string {
	switch k {
	case TypeExprPrimitive:
		return "primitive"
	case TypeExprNamed:
		return "named"
	case TypeExprList:
		return "list"
	case TypeExprMap:
		return "map"
	case TypeExprTypeParam:
		return "type_param"
	default:
		return fmt.Sprintf("kind(%d)", uint8(k))
	}
}

// TypeExpr describes a schema type expression.
type TypeExpr struct {
	Kind     TypeExprKind
	Name     string
	Element  *TypeExpr
	Key      *TypeExpr
	Value    *TypeExpr
	TypeArgs []TypeExpr
	Optional bool
}

// PrimitiveType returns a primitive [TypeExpr].
func PrimitiveType(name string) TypeExpr { return TypeExpr{Kind: TypeExprPrimitive, Name: name} }

// NamedType returns a named [TypeExpr], optionally parameterized by args.
func NamedType(name string, args ...TypeExpr) TypeExpr {
	return TypeExpr{Kind: TypeExprNamed, Name: name, TypeArgs: args}
}

// ListType returns a list [TypeExpr] with the given element type.
func ListType(element TypeExpr) TypeExpr { return TypeExpr{Kind: TypeExprList, Element: &element} }

// MapType returns a map [TypeExpr] with the given key and value types.
func MapType(key, value TypeExpr) TypeExpr {
	return TypeExpr{Kind: TypeExprMap, Key: &key, Value: &value}
}

// TypeParamType returns a type-parameter [TypeExpr].
func TypeParamType(name string) TypeExpr { return TypeExpr{Kind: TypeExprTypeParam, Name: name} }

// OptionalType returns the optional form of expr.
func OptionalType(expr TypeExpr) TypeExpr {
	expr.Optional = true
	return expr
}

// String formats t in schema syntax.
func (t TypeExpr) String() string { return t.format(false) }

// CanonicalTypeExpr formats t for wire IDs and pipeline splices.
func CanonicalTypeExpr(t TypeExpr) string { return t.format(true) }

func (t TypeExpr) format(wire bool) string {
	sep := ", "
	if wire {
		sep = ","
	}

	base := t.Name
	switch t.Kind {
	case TypeExprList:
		var elem string
		if t.Element != nil {
			elem = t.Element.format(wire)
		}
		if wire && elem == "" {
			return ""
		}
		base = "list<" + elem + ">"
	case TypeExprMap:
		var k, v string
		if t.Key != nil {
			k = t.Key.format(wire)
		}
		if t.Value != nil {
			v = t.Value.format(wire)
		}
		if wire && (k == "" || v == "") {
			return ""
		}
		base = "map<" + k + sep + v + ">"
	case TypeExprNamed:
		if wire && base == "" {
			return ""
		}
		if len(t.TypeArgs) > 0 {
			args := make([]string, len(t.TypeArgs))
			for i, arg := range t.TypeArgs {
				args[i] = arg.format(wire)
				if wire && args[i] == "" {
					return ""
				}
			}
			base += "<" + strings.Join(args, sep) + ">"
		}
	case TypeExprPrimitive, TypeExprTypeParam:
	default:
		if wire {
			return ""
		}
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
		cp.Methods[i].Response = CopyTypeExpr(cp.Methods[i].Response)
		cp.Methods[i].HTTP = slices.Clone(cp.Methods[i].HTTP)
	}
	cp.Types = slices.Clone(schema.Types)
	for i := range cp.Types {
		cp.Types[i].TypeParams = slices.Clone(cp.Types[i].TypeParams)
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
		fields[i].Type = CopyTypeExpr(fields[i].Type)
	}
	return fields
}

// CopyTypeExpr returns an independent copy of expr.
func CopyTypeExpr(expr TypeExpr) TypeExpr {
	if expr.Element != nil {
		element := CopyTypeExpr(*expr.Element)
		expr.Element = &element
	}
	if expr.Key != nil {
		key := CopyTypeExpr(*expr.Key)
		expr.Key = &key
	}
	if expr.Value != nil {
		value := CopyTypeExpr(*expr.Value)
		expr.Value = &value
	}
	expr.TypeArgs = slices.Clone(expr.TypeArgs)
	for i, arg := range expr.TypeArgs {
		expr.TypeArgs[i] = CopyTypeExpr(arg)
	}
	return expr
}

// TypeParamEnv maps typ's type parameter names to args.
// It returns nil when typ is non-generic or arity does not match.
func TypeParamEnv(typ *Type, args []TypeExpr) map[string]TypeExpr {
	if typ == nil || len(typ.TypeParams) == 0 || len(typ.TypeParams) != len(args) {
		return nil
	}
	env := make(map[string]TypeExpr, len(typ.TypeParams))
	for i, param := range typ.TypeParams {
		env[param] = args[i]
	}
	return env
}

// SubstituteTypeExpr replaces type-parameter references in expr using env.
func SubstituteTypeExpr(expr TypeExpr, env map[string]TypeExpr) TypeExpr {
	if len(env) == 0 {
		return expr
	}
	switch expr.Kind {
	case TypeExprTypeParam:
		if sub, ok := env[expr.Name]; ok {
			sub = CopyTypeExpr(sub)
			sub.Optional = sub.Optional || expr.Optional
			return sub
		}
	case TypeExprList:
		if expr.Element != nil {
			elem := SubstituteTypeExpr(*expr.Element, env)
			expr.Element = &elem
		}
	case TypeExprMap:
		if expr.Key != nil {
			k := SubstituteTypeExpr(*expr.Key, env)
			expr.Key = &k
		}
		if expr.Value != nil {
			v := SubstituteTypeExpr(*expr.Value, env)
			expr.Value = &v
		}
	case TypeExprNamed:
		if len(expr.TypeArgs) > 0 {
			args := make([]TypeExpr, len(expr.TypeArgs))
			for i, arg := range expr.TypeArgs {
				args[i] = SubstituteTypeExpr(arg, env)
			}
			expr.TypeArgs = args
		}
	}
	return expr
}

// SubstituteFields returns a copy of fields with type parameters replaced using env.
func SubstituteFields(fields []Field, env map[string]TypeExpr) []Field {
	if len(env) == 0 || len(fields) == 0 {
		return fields
	}
	out := make([]Field, len(fields))
	for i, f := range fields {
		f.Type = SubstituteTypeExpr(f.Type, env)
		out[i] = f
	}
	return out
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
	m := findMethod(schema, id)
	if m == nil {
		return Method{}, false
	}
	return *m, true
}

func findMethod(schema *Schema, id uint32) *Method {
	if schema == nil {
		return nil
	}
	for i := range schema.Methods {
		if schema.Methods[i].ID == id {
			return &schema.Methods[i]
		}
	}
	return nil
}

// LookupConstructor returns the constructor with id.
func LookupConstructor(schema *Schema, id uint32) (Constructor, bool) {
	if schema == nil {
		return Constructor{}, false
	}
	for i := range schema.Types {
		ctors := schema.Types[i].Constructors
		for j := range ctors {
			if ctors[j].ID == id {
				return ctors[j], true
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

// LookupType returns the named type in schema, or nil if it is absent.
func LookupType(schema *Schema, name string) *Type {
	if schema == nil {
		return nil
	}
	for i := range schema.Types {
		if schema.Types[i].Name == name {
			return &schema.Types[i]
		}
	}
	return nil
}

// SpliceCompatible reports whether a pipeline can splice src into dst,
// ignoring optional markers.
// A newtype matches its underlying primitive but no other newtype.
func SpliceCompatible(schema *Schema, src, dst TypeExpr) bool {
	if src.Kind == TypeExprPrimitive && dst.Kind == TypeExprNamed {
		src, dst = dst, src
	}
	if src.Kind == TypeExprNamed && dst.Kind == TypeExprPrimitive {
		t := LookupType(schema, src.Name)
		return t != nil && t.Kind == TypeNewtype && t.Underlying == dst.Name
	}
	if src.Kind != dst.Kind {
		return false
	}
	switch src.Kind {
	case TypeExprPrimitive:
		return src.Name == dst.Name
	case TypeExprList:
		return src.Element != nil && dst.Element != nil && SpliceCompatible(schema, *src.Element, *dst.Element)
	case TypeExprMap:
		return src.Key != nil && dst.Key != nil && src.Value != nil && dst.Value != nil &&
			SpliceCompatible(schema, *src.Key, *dst.Key) &&
			SpliceCompatible(schema, *src.Value, *dst.Value)
	case TypeExprNamed:
		if src.Name != dst.Name || len(src.TypeArgs) != len(dst.TypeArgs) {
			return false
		}
		for i := range src.TypeArgs {
			if !SpliceCompatible(schema, src.TypeArgs[i], dst.TypeArgs[i]) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
