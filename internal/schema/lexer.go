// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"strconv"
	"strings"
)

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokIdent
	tokNumber
	tokString
	tokDoc
	tokColon
	tokColonColon
	tokSemi
	tokComma
	tokEqual
	tokQuest
	tokLess
	tokGreater
	tokLBrace
	tokRBrace
	tokStar
	tokArrow
)

type token struct {
	kind     tokKind
	text     string
	position Position
}

type lexer struct {
	filename string
	source   string
	offset   int
	line     int
	column   int
}

func (l *lexer) next() (token, error) {
	for l.offset < len(l.source) && isSpace(l.source[l.offset]) {
		l.advance()
	}

	pos := l.position()
	if l.offset == len(l.source) {
		return token{
			kind:     tokEOF,
			position: pos,
		}, nil
	}

	if strings.HasPrefix(l.source[l.offset:], "//") {
		l.advance()
		l.advance()
		start := l.offset
		for l.offset < len(l.source) && l.source[l.offset] != '\n' {
			l.advance()
		}
		return token{
			kind:     tokDoc,
			text:     strings.TrimPrefix(strings.TrimRight(l.source[start:l.offset], " \t\r"), " "),
			position: pos,
		}, nil
	}

	if strings.HasPrefix(l.source[l.offset:], "->") {
		l.advance()
		l.advance()
		return token{
			kind:     tokArrow,
			text:     "->",
			position: pos,
		}, nil
	}

	if strings.HasPrefix(l.source[l.offset:], "::") {
		l.advance()
		l.advance()
		return token{
			kind:     tokColonColon,
			text:     "::",
			position: pos,
		}, nil
	}

	if isIdentStart(l.source[l.offset]) {
		start := l.offset
		for l.offset < len(l.source) && isIdentCont(l.source[l.offset]) {
			l.advance()
		}
		return token{
			kind:     tokIdent,
			text:     l.source[start:l.offset],
			position: pos,
		}, nil
	}

	if isDigit(l.source[l.offset]) {
		start := l.offset
		for l.offset < len(l.source) && isDigit(l.source[l.offset]) {
			l.advance()
		}
		return token{
			kind:     tokNumber,
			text:     l.source[start:l.offset],
			position: pos,
		}, nil
	}

	if l.source[l.offset] == '"' {
		start := l.offset
		l.advance()
		for l.offset < len(l.source) && l.source[l.offset] != '"' {
			if l.source[l.offset] == '\n' {
				return token{}, diagnostic(pos, "unterminated string")
			}
			if l.source[l.offset] == '\\' {
				l.advance()
				if l.offset == len(l.source) {
					break
				}
			}
			l.advance()
		}
		if l.offset == len(l.source) {
			return token{}, diagnostic(pos, "unterminated string")
		}
		l.advance()
		v, err := strconv.Unquote(l.source[start:l.offset])
		if err != nil {
			return token{}, diagnostic(pos, "invalid string: %v", err)
		}
		return token{
			kind:     tokString,
			text:     v,
			position: pos,
		}, nil
	}

	v := l.source[l.offset]
	l.advance()
	var kind tokKind
	switch v {
	case ':':
		kind = tokColon
	case ';':
		kind = tokSemi
	case ',':
		kind = tokComma
	case '=':
		kind = tokEqual
	case '?':
		kind = tokQuest
	case '<':
		kind = tokLess
	case '>':
		kind = tokGreater
	case '{':
		kind = tokLBrace
	case '}':
		kind = tokRBrace
	case '*':
		kind = tokStar
	default:
		return token{}, diagnostic(pos, "unexpected character %q", v)
	}
	return token{
		kind:     kind,
		text:     string(v),
		position: pos,
	}, nil
}

func (l *lexer) position() Position {
	return Position{
		Filename: l.filename,
		Line:     l.line,
		Column:   l.column,
	}
}

func (l *lexer) advance() {
	b := l.source[l.offset]
	l.offset++
	if b == '\n' {
		l.line++
		l.column = 1
		return
	}
	l.column++
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func isIdentStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || b >= '0' && b <= '9' || b == '.'
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
