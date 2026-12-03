// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"fmt"
	"strings"
	"testing"

	"go.astrophena.name/base/testutil"
)

func memLoader(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		src, ok := files[path]
		if !ok {
			return nil, fmt.Errorf("file not found: %s", path)
		}
		return []byte(src), nil
	}
}

func TestUseImports(t *testing.T) {
	files := map[string]string{
		"common/errors.plug": `
// Shared API errors.
package common version 1

// APIError is an application error.
type APIError

// notFound reports a missing resource.
notFound
  // id identifies the resource.
  id: string
= APIError httpStatus 404

// invalidArgument reports an invalid field.
invalidArgument
  // field names the invalid field.
  field: string
= APIError httpStatus 400

// unavailable reports a temporary failure.
unavailable
  // message describes the failure.
  message: string
= APIError httpStatus 503
`,
		"common/pagination.plug": `
// Shared pagination types.
package common version 1

// Cursor continues a listing.
type Cursor = string

// page holds a page of items.
page
  // items holds page elements.
  items: list<T>
  // next continues the listing.
  next: Cursor?
= Page<T>
`,
		"svc/schema.plug": `
// Service using shared types.
package svc version 1

use "../common/pagination.plug"::Page

// API errors category.
category "Errors"
use "../common/errors.plug"::{notFound, invalidArgument}

// sqlError reports a database query failure.
sqlError
  // message describes the failure.
  message: string
= APIError httpStatus 400

// Users category.
category "Users"

// user describes a user.
user
  // id identifies the user.
  id: i64
  // createdAt is the creation time.
  createdAt: time
  // labels holds key-value labels.
  labels: map<string, string>
= User

// svc.listUsers lists users.
svc.listUsers
  // cursor continues the listing.
  cursor: Cursor?
-> Page<User>
  throws APIError
  public
  http GET "/v1/users"
`,
	}

	s, err := ParseWithLoader("svc/schema.plug", memLoader(files))
	if err != nil {
		t.Fatalf("ParseWithLoader: %v", err)
	}

	rt := RuntimeSchema(s)
	reparsed, err := Parse("remote.plug", []byte(rt.Source))
	if err != nil {
		t.Fatalf("reparse formatted Source: %v\n%s", err, rt.Source)
	}
	rt2 := RuntimeSchema(reparsed)
	testutil.AssertEqual(t, rt2.Family, rt.Family)
	testutil.AssertEqual(t, rt2.Fingerprint, rt.Fingerprint)

	// unavailable was not imported.
	var errCtors []string
	for _, typ := range rt.Types {
		if typ.Name == "APIError" {
			for _, c := range typ.Constructors {
				errCtors = append(errCtors, c.Name)
			}
		}
	}
	testutil.AssertEqual(t, errCtors, []string{"invalidArgument", "notFound", "sqlError"})

	if issues := Lint(s); len(issues) != 0 {
		t.Fatalf("Lint issues = %v, want none", issues)
	}
}

func TestUseImportErrors(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		root  string
		want  string
	}{
		"cycle": {
			files: map[string]string{
				"a.plug": `package a; use "b.plug"::*`,
				"b.plug": `package b; use "a.plug"::*`,
			},
			root: "a.plug",
			want: "circular schema import",
		},
		"import method": {
			files: map[string]string{
				"other.plug": `package other; other.ping -> void`,
				"main.plug":  `package main; use "other.plug"::other.ping`,
			},
			root: "main.plug",
			want: "cannot import method",
		},
		"unknown item": {
			files: map[string]string{
				"other.plug": `package other; type ID = i64`,
				"main.plug":  `package main; use "other.plug"::Missing`,
			},
			root: "main.plug",
			want: "unknown type or constructor",
		},
		"absolute path": {
			files: map[string]string{
				"main.plug": `package main; use "/etc/passwd"::*`,
			},
			root: "main.plug",
			want: "must be relative",
		},
		"duplicate item": {
			files: map[string]string{
				"other.plug": `package other; type ID = i64`,
				"main.plug":  `package main; use "other.plug"::{ID, ID}`,
			},
			root: "main.plug",
			want: "duplicate use import item",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseWithLoader(tc.root, memLoader(tc.files))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseWithLoader() = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestUseDiamondImport(t *testing.T) {
	files := map[string]string{
		"base.plug": `
package base version 1
type ID = string
`,
		"left.plug": `
package left version 1
use "base.plug"::ID
leftItem id: ID = LeftItem
`,
		"right.plug": `
package right version 1
use "base.plug"::ID
rightItem id: ID = RightItem
`,
		"main.plug": `
package main version 1
use "left.plug"::LeftItem
use "right.plug"::RightItem
pair left: LeftItem right: RightItem = Pair
main.get -> Pair
`,
	}

	s, err := ParseWithLoader("main.plug", memLoader(files))
	if err != nil {
		t.Fatalf("ParseWithLoader: %v", err)
	}
	testutil.AssertEqual(t, len(s.newtypes), 1)
	testutil.AssertEqual(t, s.newtypes[0].name, "ID")
}
