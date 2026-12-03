// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package browser renders Plug schema documentation and embeds its static assets.
package browser

//go:generate go tool templ fmt .
//go:generate go tool templ generate -include-version=false

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"go/doc/comment"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/doc"
	"go.astrophena.name/plug/plugimpl"
	syntax "go.astrophena.name/plug/syntax/chroma"

	"github.com/a-h/templ"
	"github.com/alecthomas/chroma/v2"
)

// New returns a schema browser with HTML pages and an index.md download.
// Serve it with [go.astrophena.name/base/web.Server] using [StaticFS].
func New(schema *plug.Schema) (http.Handler, error) {
	if err := plugimpl.ValidateSchema(schema); err != nil {
		return nil, err
	}

	b := &browser{
		schema:       schema,
		docs:         doc.NewParser(schema),
		methods:      make([]method, 0, len(schema.Methods)),
		methodByName: make(map[string]method, len(schema.Methods)),
		types:        make([]typeDoc, 0, len(schema.Types)),
		typeByName:   make(map[string]typeDoc, len(schema.Types)),
	}
	b.initMethods()
	b.initTypes()
	if err := b.initCategories(); err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", b.serveIndex)
	mux.HandleFunc("GET /index.md", b.serveMarkdown)
	mux.HandleFunc("GET /methods/{method}", b.serveMethod)
	mux.HandleFunc("GET /types/{type}", b.serveType)
	mux.HandleFunc("GET /protocol", b.serveProtocol)
	return mux, nil
}

func (b *browser) initMethods() {
	methods := slices.Clone(b.schema.Methods)
	slices.SortFunc(methods, func(a, b plug.Method) int {
		return strings.Compare(a.Name, b.Name)
	})

	for _, info := range methods {
		item := method{
			Method: info,
		}
		b.httpRoutes += len(info.HTTP)

		if info.Error != "" {
			for _, typ := range b.schema.Types {
				if typ.Name == info.Error {
					item.Errors = typ.Constructors
					break
				}
			}
		}

		b.methods = append(b.methods, item)
		b.methodByName[info.Name] = item
	}
}

func (b *browser) initTypes() {
	types := slices.Clone(b.schema.Types)
	slices.SortFunc(types, func(a, b plug.Type) int {
		return strings.Compare(a.Name, b.Name)
	})

	for _, typ := range types {
		item := typeDoc{
			Type: typ,
		}
		for _, m := range b.methods {
			info := m.Method
			if usesType(info.Fields, typ.Name) {
				item.Requests = append(item.Requests, info)
			}
			if typeReferences(info.Response, typ.Name) {
				item.Responses = append(item.Responses, info)
			}
			if info.Error == typ.Name {
				item.Failures = append(item.Failures, info)
			}
		}

		for _, owner := range types {
			if owner.Name == typ.Name {
				continue
			}
			for _, constructor := range owner.Constructors {
				if usesType(constructor.Fields, typ.Name) {
					item.Types = append(item.Types, owner)
					break
				}
			}
		}

		b.types = append(b.types, item)
		b.typeByName[typ.Name] = item
	}
}

func (b *browser) initCategories() error {
	var (
		methodOwner = make(map[string]string)
		typeOwner   = make(map[string]string)
	)

	for _, info := range b.schema.Categories {
		if info.Name == "" || info.Name != strings.TrimSpace(info.Name) {
			return fmt.Errorf("browser: schema contains an empty or padded category %q", info.Name)
		}
		if len(info.Types) == 0 && len(info.Methods) == 0 {
			return fmt.Errorf("browser: category %q contains no types or methods", info.Name)
		}

		item := category{
			Name:          info.Name,
			Documentation: info.Documentation,
		}
		for _, name := range info.Methods {
			m, ok := b.methodByName[name]
			if !ok {
				return fmt.Errorf("browser: category %q contains unknown method %q", info.Name, name)
			}
			if prev, ok := methodOwner[name]; ok {
				return fmt.Errorf("browser: method %q appears in categories %q and %q", name, prev, info.Name)
			}
			methodOwner[name] = info.Name
			item.Methods = append(item.Methods, m)
		}
		for _, name := range info.Types {
			typ, ok := b.typeByName[name]
			if !ok {
				return fmt.Errorf("browser: category %q contains unknown type %q", info.Name, name)
			}
			if prev, ok := typeOwner[name]; ok {
				return fmt.Errorf("browser: type %q appears in categories %q and %q", name, prev, info.Name)
			}
			typeOwner[name] = info.Name
			item.Types = append(item.Types, typ)
		}

		slices.SortFunc(item.Methods, func(a, b method) int {
			return strings.Compare(a.Name, b.Name)
		})
		slices.SortFunc(item.Types, func(a, b typeDoc) int {
			return strings.Compare(a.Name, b.Name)
		})
		if len(item.Methods) > 0 {
			b.methodCategories = append(b.methodCategories, item)
		}
		if len(item.Types) > 0 {
			b.typeCategories = append(b.typeCategories, item)
		}
	}

	if len(b.methodCategories) > 0 {
		for _, m := range b.methods {
			if _, ok := methodOwner[m.Name]; !ok {
				b.otherMethods = append(b.otherMethods, m)
			}
		}
	}

	if len(b.typeCategories) > 0 {
		for _, typ := range b.types {
			if _, ok := typeOwner[typ.Name]; !ok {
				b.otherTypes = append(b.otherTypes, typ)
			}
		}
	}
	return nil
}

type browser struct {
	schema     *plug.Schema
	docs       *doc.Parser
	httpRoutes int

	methods          []method
	methodByName     map[string]method
	methodCategories []category
	otherMethods     []method

	types          []typeDoc
	typeByName     map[string]typeDoc
	typeCategories []category
	otherTypes     []typeDoc
}

type method struct {
	plug.Method
	Errors []plug.Constructor
}

type category struct {
	Name          string
	Documentation string
	Methods       []method
	Types         []typeDoc
}

type typeDoc struct {
	plug.Type
	Requests  []plug.Method
	Responses []plug.Method
	Failures  []plug.Method
	Types     []plug.Type
}

type page struct {
	browser *browser
	origin  string
	root    string
	title   string
}

func (b *browser) serviceName() string {
	return strings.ToUpper(b.schema.Package[:1]) + b.schema.Package[1:]
}

func (p page) homeURL() string {
	if p.root == "" {
		return "./"
	}
	return p.root
}

func (p page) methodsURL() string { return p.homeURL() + "#methods" }

func (p page) typesURL() string { return p.homeURL() + "#types" }

func (p page) httpURL() string { return p.homeURL() + "#http" }

func (p page) schemaURL() string { return p.homeURL() + "#schema" }

func (p page) protocolURL() string { return p.homeURL() + "protocol" }

func (p page) markdownURL() string { return p.homeURL() + "index.md" }

func (p page) methodURL(name string) string {
	return p.root + "methods/" + url.PathEscape(name)
}

func (p page) typeURL(name string) string {
	return p.root + "types/" + url.PathEscape(name)
}

func (p page) tokens(source string) []token {
	raw, err := chroma.Tokenise(chroma.Coalesce(syntax.Lexer), nil, source)
	if err != nil {
		return []token{{Text: source}}
	}
	result := make([]token, 0, len(raw))
	for _, item := range raw {
		tok := token{Text: item.Value}
		switch item.Type {
		case chroma.CommentSingle:
			tok.Class = "comment"
		case chroma.StringDouble, chroma.StringEscape:
			tok.Class = "string"
		case chroma.NumberInteger:
			tok.Class = "number"
		case chroma.Keyword, chroma.NameBuiltin:
			tok.Class = "keyword"
		case chroma.KeywordType:
			tok.Class = "primitive"
		default:
			if p.browser.hasMethod(item.Value) {
				tok.Class = "method"
				tok.Href = p.methodURL(item.Value)
			} else if p.browser.hasType(item.Value) {
				tok.Class = "type"
				tok.Href = p.typeURL(item.Value)
			}
		}
		result = append(result, tok)
	}
	return result
}

type token struct {
	Text  string
	Class string
	Href  string
}

func (b *browser) serveIndex(w http.ResponseWriter, r *http.Request) {
	b.render(w, r, indexPage(page{
		browser: b,
		title:   b.serviceName() + " API",
	}))
}

func (b *browser) serveMethod(w http.ResponseWriter, r *http.Request) {
	m, ok := b.methodByName[r.PathValue("method")]
	if !ok {
		http.NotFound(w, r)
		return
	}

	b.render(w, r, methodPage(page{
		browser: b,
		origin:  requestOrigin(r),
		root:    "../",
		title:   m.Name,
	}, m))
}

func (b *browser) serveType(w http.ResponseWriter, r *http.Request) {
	typ, ok := b.typeByName[r.PathValue("type")]
	if !ok {
		http.NotFound(w, r)
		return
	}

	b.render(w, r, typePage(page{
		browser: b,
		root:    "../",
		title:   typ.Name,
	}, typ))
}

func (b *browser) serveProtocol(w http.ResponseWriter, r *http.Request) {
	b.render(w, r, protocolPage(page{
		browser: b,
		root:    "./",
		title:   "Plug protocol",
	}))
}

func (b *browser) render(w http.ResponseWriter, r *http.Request, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		http.Error(w, fmt.Sprintf("browser: render schema browser: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	w.Write(buf.Bytes())
}

func (b *browser) hasMethod(name string) bool {
	_, ok := b.methodByName[name]
	return ok
}

func (b *browser) hasType(name string) bool {
	_, ok := b.typeByName[name]
	return ok
}

func fingerprint(value [32]byte) string { return fmt.Sprintf("%x", value) }

type declaration struct {
	Source        string
	Documentation string
	ID            uint32
	HTTPStatus    int
	Fields        []plug.Field
}

func typeDisplayName(typ plug.Type) string {
	if len(typ.TypeParams) == 0 {
		return typ.Name
	}
	return typ.Name + "<" + strings.Join(typ.TypeParams, ", ") + ">"
}

func typeDeclarations(typ plug.Type) []declaration {
	if typ.Kind == plug.TypeNewtype {
		return []declaration{
			{
				Source: "type " + typ.Name + " = " + typ.Underlying,
			},
		}
	}
	resultName := typeDisplayName(typ)
	result := make([]declaration, 0, len(typ.Constructors))
	for _, constructor := range typ.Constructors {
		var source strings.Builder
		source.WriteString(constructor.Name)
		for _, field := range constructor.Fields {
			source.WriteString("\n  ")
			source.WriteString(field.Name)
			source.WriteString(": ")
			source.WriteString(field.Type.String())
		}
		source.WriteString("\n= ")
		source.WriteString(resultName)
		if constructor.HTTPStatus != 0 {
			source.WriteString(" httpStatus ")
			source.WriteString(strconv.Itoa(constructor.HTTPStatus))
		}
		result = append(result, declaration{
			Source:        source.String(),
			Documentation: constructor.Documentation,
			ID:            constructor.ID,
			HTTPStatus:    constructor.HTTPStatus,
			Fields:        constructor.Fields,
		})
	}
	return result
}

func methodDeclaration(m plug.Method) string {
	var sb strings.Builder
	sb.WriteString(m.Name)
	for _, field := range m.Fields {
		sb.WriteString("\n  ")
		sb.WriteString(field.Name)
		sb.WriteString(": ")
		sb.WriteString(field.Type.String())
	}
	sb.WriteString("\n-> ")
	sb.WriteString(m.Response.String())
	if m.Error != "" {
		sb.WriteString("\n  throws ")
		sb.WriteString(m.Error)
	}
	if m.Public {
		sb.WriteString("\n  public")
	} else {
		sb.WriteString("\n  requires ")
		sb.WriteString(m.Permission)
	}
	for _, binding := range m.HTTP {
		sb.WriteString("\n  http ")
		sb.WriteString(binding.Verb)
		sb.WriteByte(' ')
		sb.WriteString(strconv.Quote(binding.Path))
	}
	return sb.String()
}

func typeKind(typ plug.Type) string {
	if typ.Error {
		return "error"
	}
	switch typ.Kind {
	case plug.TypeNewtype:
		return "newtype"
	case plug.TypeRecord:
		return "record"
	case plug.TypeSum:
		return "sum type"
	default:
		return "type"
	}
}

func hasDocs(fields []plug.Field) bool {
	return slices.ContainsFunc(fields, func(field plug.Field) bool {
		return field.Documentation != ""
	})
}

func usesType(fields []plug.Field, name string) bool {
	return slices.ContainsFunc(fields, func(field plug.Field) bool {
		return typeReferences(field.Type, name)
	})
}

func hexID(value uint32) string { return fmt.Sprintf("0x%08x", value) }

func typeReferences(typ plug.TypeExpr, name string) bool {
	switch typ.Kind {
	case plug.TypeExprList:
		return typ.Element != nil && typeReferences(*typ.Element, name)
	case plug.TypeExprMap:
		return (typ.Key != nil && typeReferences(*typ.Key, name)) ||
			(typ.Value != nil && typeReferences(*typ.Value, name))
	case plug.TypeExprNamed:
		if typ.Name == name {
			return true
		}
		return slices.ContainsFunc(typ.TypeArgs, func(arg plug.TypeExpr) bool {
			return typeReferences(arg, name)
		})
	}
	return false
}

//go:embed static
var assets embed.FS

// StaticFS combines files with browser assets.
// Earlier files take precedence.
// Pass it to [go.astrophena.name/base/web.Server.StaticFS].
func StaticFS(files ...fs.FS) fs.FS {
	result := make(overlayFS, 0, len(files)+1)
	for _, f := range files {
		if f != nil {
			result = append(result, f)
		}
	}
	return append(result, assets)
}

type overlayFS []fs.FS

func (o overlayFS) Open(name string) (fs.File, error) {
	for _, f := range o {
		file, err := f.Open(name)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}

	return nil, &fs.PathError{
		Op:   "open",
		Path: name,
		Err:  fs.ErrNotExist,
	}
}

func (b *browser) commentPrinter(headingLevel int, linkURL func(*comment.DocLink) string) comment.Printer {
	return comment.Printer{
		HeadingLevel: headingLevel,
		HeadingID:    func(*comment.Heading) string { return "" },
		DocLinkURL:   linkURL,
	}
}

func (p page) docHTML(text string) string {
	printer := p.browser.commentPrinter(4, func(link *comment.DocLink) string {
		if p.browser.hasMethod(link.Name) {
			return p.methodURL(link.Name)
		}
		return p.typeURL(link.Name)
	})
	return string(printer.HTML(p.browser.docs.Parse(text)))
}
