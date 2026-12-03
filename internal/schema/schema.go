// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package schema parses and validates Plug schemas.
package schema

import (
	"fmt"
	gotoken "go/token"
	"strings"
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
	response      typeRef
	errorType     *typeRef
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
	typ           typeRef
	position      Position
}

type typeRef struct {
	name     string
	element  *typeRef  // non-nil for lists
	key      *typeRef  // non-nil for maps
	value    *typeRef  // non-nil for maps
	args     []typeRef // non-empty for parameterized types
	optional bool
}

// String formats t in readable schema syntax.
func (t typeRef) String() string { return t.format(", ") }

// canonical formats t for wire identity text with no spaces.
func (t typeRef) canonical() string { return t.format(",") }

func (t typeRef) format(sep string) string {
	var s string
	switch {
	case t.element != nil:
		s = "list<" + t.element.format(sep) + ">"
	case t.key != nil && t.value != nil:
		s = "map<" + t.key.format(sep) + sep + t.value.format(sep) + ">"
	default:
		s = t.name
		if len(t.args) > 0 {
			parts := make([]string, len(t.args))
			for i, arg := range t.args {
				parts[i] = arg.format(sep)
			}
			s += "<" + strings.Join(parts, sep) + ">"
		}
	}
	if t.optional {
		s += "?"
	}
	return s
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

func (t typeRef) isPlainName() bool {
	return t.element == nil && t.key == nil && len(t.args) == 0
}

func isRaw(ref typeRef) bool {
	return ref.name == "raw" && ref.isPlainName() && !ref.optional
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
