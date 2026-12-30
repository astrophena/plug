// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"testing"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug/example/greeter"
)

func TestRuntimeSchema(t *testing.T) {
	s, err := ParseFile("../../example/greeter/schema.plug")
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, RuntimeSchema(s), greeter.Schema)
}

func TestRuntimeOwnership(t *testing.T) {
	const src = `
package x
category "Items"
type ID = i64
item id: ID labels: list<string> = Item
page items: list<T> = Page<T>
x.z labels: list<string> -> Item public http POST "/z" http GET "/z"
x.a -> Page<Item> public
`
	var (
		s    = mustParse(t, src)
		want = RuntimeSchema(mustParse(t, src))
		got  = RuntimeSchema(s)
	)
	got.Categories[0].Types[0] = "Changed"
	got.Methods[0].Response.TypeArgs[0].Name = "Changed"
	got.Methods[1].HTTP[0].Path = "/changed"
	got.Types[1].Constructors[0].Fields[1].Type.Element.Name = "bytes"

	testutil.AssertEqual(t, RuntimeSchema(s), want)
}
