// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package schema parses and validates Plug schemas.
package schema

import (
	"fmt"
	gotoken "go/token"
	"strings"

	"go.astrophena.name/plug"
)

// Schema is a parsed and validated Plug schema.
type Schema struct {
	packageName   string
	position      Position
	major         uint16
	documentation string
	uses          []useDecl
	permissions   []permission
	newtypes      []newtype
	types         []declaredType // record and sum documentation declarations
	constructors  []constructor
	categories    []category
	methods       []method
}

type useDecl struct {
	path     string
	all      bool
	items    []string
	category int
	position Position
}

type category struct {
	name          string
	documentation string
	types         []string
	methods       []string
	position      Position
}

type declaredType struct {
	name          string
	typeParams    []string
	documentation string
	position      Position
}

type permission struct {
	name          string
	documentation string
	position      Position
}

type newtype struct {
	name          string
	documentation string
	base          string
	position      Position
}

type constructor struct {
	name          string
	documentation string
	fields        []field // wire order
	result        string
	typeParams    []string
	position      Position
	id            uint32
	httpStatus    int
}

type method struct {
	name          string
	documentation string
	fields        []field // wire order
	response      plug.TypeExpr
	errorType     *plug.TypeExpr
	position      Position
	id            uint32
	public        bool
	permission    string
	http          []httpBinding
}

type httpBinding struct {
	verb     string
	path     string
	position Position
}

type field struct {
	name          string
	documentation string
	typ           plug.TypeExpr
	position      Position
}

func formatTypeParams(params []string, sep string) string {
	if len(params) == 0 {
		return ""
	}
	return "<" + strings.Join(params, sep) + ">"
}

func isPrimitive(name string) bool {
	switch name {
	case "bool", "bytes", "f64", "i32", "i64", "raw", "string", "time", "u32", "u64", "void":
		return true
	}
	return false
}

func isRaw(ref plug.TypeExpr) bool {
	return ref.Name == "raw" && len(ref.TypeArgs) == 0 && !ref.Optional
}

func validIdentifier(name string) bool {
	return gotoken.IsIdentifier(name) && name != "_"
}

// Position identifies a source location.
// Line and Column are one-based; Column counts bytes.
type Position struct {
	Filename string
	Line     int
	Column   int
}

// String returns filename:line:column, omitting an empty filename.
func (p Position) String() string {
	if p.Filename == "" {
		return fmt.Sprintf("%d:%d", p.Line, p.Column)
	}
	return fmt.Sprintf("%s:%d:%d", p.Filename, p.Line, p.Column)
}

// Error is a diagnostic at a source position.
type Error struct {
	Position Position
	Message  string
}

// Error returns the source position and diagnostic message.
func (e *Error) Error() string { return e.Position.String() + ": " + e.Message }

func diagnostic(pos Position, format string, values ...any) error {
	return &Error{
		Position: pos,
		Message:  fmt.Sprintf(format, values...),
	}
}

func walkType(t *plug.TypeExpr, visit func(*plug.TypeExpr)) {
	visit(t)
	switch t.Kind {
	case plug.TypeExprList:
		walkType(t.Element, visit)
	case plug.TypeExprMap:
		walkType(t.Key, visit)
		walkType(t.Value, visit)
	case plug.TypeExprNamed:
		for i := range t.TypeArgs {
			walkType(&t.TypeArgs[i], visit)
		}
	}
}
