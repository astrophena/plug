// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"slices"
	"strconv"
	"strings"

	"go.astrophena.name/plug/internal/doc"
)

// Parse parses and validates src as a Plug schema.
func Parse(filename string, src []byte) (*Schema, error) {
	p := &parser{
		lexer: lexer{
			filename: filename,
			source:   string(src),
			line:     1,
			column:   1,
		},
	}
	s, err := p.parse()
	if err != nil {
		return nil, err
	}
	if err := validate(s); err != nil {
		return nil, err
	}
	if err := assignIDs(s); err != nil {
		return nil, err
	}
	return s, nil
}

type parser struct {
	lexer   lexer
	peek    token
	hasPeek bool
}

func (p *parser) parse() (*Schema, error) {
	docs, err := p.docs()
	if err != nil {
		return nil, err
	}
	kw, err := p.expect(tokIdent, "package")
	if err != nil {
		return nil, err
	}
	if kw.text != "package" {
		return nil, p.unexpected(kw, "package declaration")
	}

	pkg, err := p.expect(tokIdent, "package name")
	if err != nil {
		return nil, err
	}
	major := uint16(1)
	next, err := p.look()
	if err != nil {
		return nil, err
	}
	if next.kind == tokIdent && next.text == "version" {
		p.take()
		value, err := p.expect(tokNumber, "schema major version")
		if err != nil {
			return nil, err
		}
		version, err := strconv.ParseUint(value.text, 10, 16)
		if err != nil || version == 0 {
			return nil, diagnostic(value.position, "invalid schema major version %q", value.text)
		}
		major = uint16(version)
	}
	if err := p.optionalSemicolon(); err != nil {
		return nil, err
	}

	s := &Schema{
		packageName:   pkg.text,
		position:      pkg.position,
		major:         major,
		documentation: docs,
	}
	cat := -1

	for {
		doc, err := p.docs()
		if err != nil {
			return nil, err
		}
		next, err := p.look()
		if err != nil {
			return nil, err
		}
		if next.kind == tokEOF {
			if doc != "" {
				return nil, diagnostic(next.position, "documentation is not followed by a declaration")
			}
			return s, nil
		}

		name, err := p.expect(tokIdent, "declaration")
		if err != nil {
			return nil, err
		}
		if name.text == "type" {
			nt, dt, isNewtype, err := p.parseType(doc)
			if err != nil {
				return nil, err
			}
			if isNewtype {
				s.newtypes = append(s.newtypes, nt)
				appendCategoryType(s, cat, nt.name)
			} else {
				s.types = append(s.types, dt)
				appendCategoryType(s, cat, dt.name)
			}
			continue
		}
		if name.text == "permission" {
			value, err := p.parsePermission(doc)
			if err != nil {
				return nil, err
			}
			s.permissions = append(s.permissions, value)
			continue
		}
		if name.text == "category" {
			next, err := p.look()
			if err != nil {
				return nil, err
			}
			if next.kind == tokString {
				value, err := p.parseCategory(doc)
				if err != nil {
					return nil, err
				}
				s.categories = append(s.categories, value)
				cat = len(s.categories) - 1
				continue
			}
		}

		fields, delimiter, err := p.parseFields()
		if err != nil {
			return nil, err
		}
		if delimiter.kind == tokEqual {
			value, err := p.parseConstructor(name, doc, fields)
			if err != nil {
				return nil, err
			}
			s.constructors = append(s.constructors, value)
			appendCategoryType(s, cat, value.result)
		} else {
			value, err := p.parseMethod(name, doc, fields)
			if err != nil {
				return nil, err
			}
			s.methods = append(s.methods, value)
			if cat >= 0 {
				c := &s.categories[cat]
				c.methods = append(c.methods, name.text)
			}
		}
	}
}

func (p *parser) parseConstructor(name token, doc string, fields []field) (constructor, error) {
	result, err := p.expect(tokIdent, "constructor result type")
	if err != nil {
		return constructor{}, err
	}
	status := 0
	next, err := p.look()
	if err != nil {
		return constructor{}, err
	}
	if next.kind == tokIdent && next.text == "httpStatus" {
		p.take()
		value, err := p.expect(tokNumber, "HTTP status")
		if err != nil {
			return constructor{}, err
		}
		status, err = strconv.Atoi(value.text)
		if err != nil {
			return constructor{}, diagnostic(value.position, "invalid HTTP status %q", value.text)
		}
	}
	if err := p.optionalSemicolon(); err != nil {
		return constructor{}, err
	}
	return constructor{
		name:          name.text,
		documentation: doc,
		fields:        fields,
		result:        result.text,
		position:      name.position,
		httpStatus:    status,
	}, nil
}

func (p *parser) parseMethod(name token, doc string, fields []field) (method, error) {
	resp, err := p.parseTypeRef()
	if err != nil {
		return method{}, err
	}
	m := method{
		name:          name.text,
		documentation: doc,
		fields:        fields,
		response:      resp,
		position:      name.position,
		public:        true,
	}

	next, err := p.look()
	if err != nil {
		return method{}, err
	}
	if next.kind == tokIdent && next.text == "throws" {
		p.take()
		value, err := p.parseTypeRef()
		if err != nil {
			return method{}, err
		}
		m.errorType = &value
	}

	var accessSet bool
annotations:
	for {
		next, err := p.look()
		if err != nil {
			return method{}, err
		}
		if next.kind != tokIdent {
			break
		}
		switch next.text {
		case "public", "requires":
			if accessSet {
				return method{}, diagnostic(next.position, "method access is declared more than once")
			}
			p.take()
			accessSet = true
			m.public = next.text == "public"
			if !m.public {
				value, err := p.expect(tokIdent, "permission name")
				if err != nil {
					return method{}, err
				}
				m.permission = value.text
			}
		case "http":
			p.take()
			verb, err := p.expect(tokIdent, "HTTP verb")
			if err != nil {
				return method{}, err
			}
			path, err := p.expect(tokString, "quoted HTTP path")
			if err != nil {
				return method{}, err
			}
			m.http = append(m.http, httpBinding{
				verb:     verb.text,
				path:     path.text,
				position: next.position,
			})
		default:
			break annotations
		}
	}
	if err := p.optionalSemicolon(); err != nil {
		return method{}, err
	}
	return m, nil
}

func (p *parser) parseCategory(docs string) (category, error) {
	name, err := p.expect(tokString, "quoted category name")
	if err != nil {
		return category{}, err
	}
	if err := p.optionalSemicolon(); err != nil {
		return category{}, err
	}
	return category{
		name:          name.text,
		documentation: docs,
		position:      name.position,
	}, nil
}

func appendCategoryType(s *Schema, index int, name string) {
	if index < 0 {
		return
	}
	c := &s.categories[index]
	if !slices.Contains(c.types, name) {
		c.types = append(c.types, name)
	}
}

func (p *parser) parsePermission(docs string) (permission, error) {
	name, err := p.expect(tokIdent, "permission name")
	if err != nil {
		return permission{}, err
	}
	if err := p.optionalSemicolon(); err != nil {
		return permission{}, err
	}
	return permission{
		name:          name.text,
		documentation: docs,
		position:      name.position,
	}, nil
}

func (p *parser) parseType(docs string) (newtype, declaredType, bool, error) {
	name, err := p.expect(tokIdent, "type name")
	if err != nil {
		return newtype{}, declaredType{}, false, err
	}
	next, err := p.look()
	if err != nil {
		return newtype{}, declaredType{}, false, err
	}
	if next.kind == tokEqual {
		p.take()
		base, err := p.expect(tokIdent, "newtype scalar")
		if err != nil {
			return newtype{}, declaredType{}, false, err
		}
		if err := p.optionalSemicolon(); err != nil {
			return newtype{}, declaredType{}, false, err
		}
		return newtype{
			name:          name.text,
			documentation: docs,
			base:          base.text,
			position:      name.position,
		}, declaredType{}, true, nil
	}

	if err := p.optionalSemicolon(); err != nil {
		return newtype{}, declaredType{}, false, err
	}
	return newtype{}, declaredType{
		name:          name.text,
		documentation: docs,
		position:      name.position,
	}, false, nil
}

func (p *parser) parseFields() ([]field, token, error) {
	var fields []field
	for {
		docs, err := p.docs()
		if err != nil {
			return nil, token{}, err
		}
		next, err := p.look()
		if err != nil {
			return nil, token{}, err
		}
		if next.kind == tokEqual || next.kind == tokArrow {
			if docs != "" {
				return nil, token{}, diagnostic(next.position, "documentation is not followed by a field")
			}
			p.take()
			return fields, next, nil
		}
		name, err := p.expect(tokIdent, "field name, '=' or '->'")
		if err != nil {
			return nil, token{}, err
		}
		if _, err := p.expect(tokColon, "':'"); err != nil {
			return nil, token{}, err
		}
		typ, err := p.parseTypeRef()
		if err != nil {
			return nil, token{}, err
		}
		fields = append(fields, field{
			name:          name.text,
			documentation: docs,
			typ:           typ,
			position:      name.position,
		})
	}
}

func (p *parser) parseTypeRef() (typeRef, error) {
	name, err := p.expect(tokIdent, "type")
	if err != nil {
		return typeRef{}, err
	}
	ref := typeRef{
		name: name.text,
	}
	if name.text == "list" {
		if _, err := p.expect(tokLess, "'<'"); err != nil {
			return typeRef{}, err
		}
		elem, err := p.parseTypeRef()
		if err != nil {
			return typeRef{}, err
		}
		if _, err := p.expect(tokGreater, "'>'"); err != nil {
			return typeRef{}, err
		}
		ref.name = ""
		ref.element = &elem
	}
	next, err := p.look()
	if err != nil {
		return typeRef{}, err
	}
	if next.kind == tokQuest {
		p.take()
		ref.optional = true
	}
	return ref, nil
}

func (p *parser) docs() (string, error) {
	var lines []string
	for {
		next, err := p.look()
		if err != nil {
			return "", err
		}
		if next.kind != tokDoc {
			return doc.Normalize(strings.Join(lines, "\n")), nil
		}
		p.take()
		lines = append(lines, next.text)
	}
}

func (p *parser) optionalSemicolon() error {
	next, err := p.look()
	if err != nil {
		return err
	}
	if next.kind == tokSemi {
		p.take()
	}
	return nil
}

func (p *parser) expect(kind tokKind, description string) (token, error) {
	value, err := p.take()
	if err != nil {
		return token{}, err
	}
	if value.kind != kind {
		return token{}, p.unexpected(value, description)
	}
	return value, nil
}

func (p *parser) unexpected(value token, expected string) error {
	description := value.text
	if value.kind == tokEOF {
		description = "end of file"
	}
	return diagnostic(value.position, "unexpected %q; expected %s", description, expected)
}

func (p *parser) look() (token, error) {
	if p.hasPeek {
		return p.peek, nil
	}
	value, err := p.lexer.next()
	if err != nil {
		return token{}, err
	}
	p.peek = value
	p.hasPeek = true
	return value, nil
}

func (p *parser) take() (token, error) {
	value, err := p.look()
	if err != nil {
		return token{}, err
	}
	p.hasPeek = false
	return value, nil
}
