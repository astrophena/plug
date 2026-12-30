// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package generate

import (
	"bytes"
	"encoding/json/v2"
	"flag"
	"os"
	"testing"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/schema"
	"go.astrophena.name/plug/plugimpl"
)

var update = flag.Bool("update", false, "update generated fixtures")

func TestGolden(t *testing.T) {
	s := readSchema(t, "testdata/generate.plug")
	for name, gen := range map[string]func(plug.Schema) ([]byte, error){
		"generate.go":      Go,
		"generate_http.go": GoHTTPClient,
		"generate.ts":      TypeScript,
		"generate.json":    JSON,
	} {
		t.Run(name, func(t *testing.T) {
			before := plugimpl.CopySchema(&s)
			got, err := gen(s)
			if err != nil {
				t.Fatal(err)
			}

			testutil.AssertEqual(t, s, *before)
			snapshot(t, "testdata/"+name+".golden", got)
		})
	}
}

func TestComments(t *testing.T) {
	var w codeWriter
	w.comments("  ", []string{"a\nb\rc\r\nd\u2028e\u2029f"})

	testutil.AssertEqual(t, w.buf.String(), "  // a\n  // b\n  // c\n  // d\n  // e\n  // f\n")
}

func TestGoGenericMapKey(t *testing.T) {
	s := mustParse(t, `
package sets
set keys: map<K, bool> = Set<K>
sets.all -> Set<string> http GET "/all"
`)
	got, err := Go(s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"encoding/json/v2"`)) {
		t.Error("missing JSON import for the generic record decoder")
	}
}

func TestJSONEmpty(t *testing.T) {
	got, err := JSON(mustParse(t, "package empty"))
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(got, []byte("null")) {
		t.Fatalf("empty collections encoded as null:\n%s", got)
	}
	for _, want := range []string{`"documentation": ""`, `"permissions": []`} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("missing JSON field %s", want)
		}
	}
}

func TestJSONTypeOnlyErrors(t *testing.T) {
	s := mustParse(t, `
package shared
notFound = LookupError httpStatus 404
unavailable = LookupError
type UserID = string
`)
	data, err := JSON(s)
	if err != nil {
		t.Fatal(err)
	}
	var export jsonSchema
	if err := json.Unmarshal(data, &export); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(export.Types))
	for _, typ := range export.Types {
		got[typ.Name] = typ.Error
	}
	testutil.AssertEqual(t, got, map[string]bool{"LookupError": true, "UserID": false})
}

func TestDocLines(t *testing.T) {
	cases := map[string]struct {
		doc  string
		want []string
	}{
		"absent": {
			want: []string{"Widget is generated."},
		},
		"source name": {
			doc:  "widget describes a value.\n\nFurther details.",
			want: []string{"Widget describes a value.", "", "Further details."},
		},
		"free prose": {
			doc:  "A value used by callers.",
			want: []string{"Widget is generated.", "", "A value used by callers."},
		},
		"name prefix": {
			doc:  "widgetry is useful.",
			want: []string{"Widget is generated.", "", "widgetry is useful."},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := formatDocLines("Widget", "widget", "is generated.", tc.doc)
			testutil.AssertEqual(t, got, tc.want)
		})
	}
}

func mustParse(t *testing.T, src string) plug.Schema {
	t.Helper()

	s, err := schema.Parse("test.plug", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return schema.RuntimeSchema(s)
}

func readSchema(t *testing.T, path string) plug.Schema {
	t.Helper()

	s, err := schema.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return schema.RuntimeSchema(s)
}

func snapshot(t *testing.T, path string, got []byte) {
	t.Helper()

	if *update {
		if err := os.WriteFile(path, got, 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	testutil.AssertEqual(t, string(got), string(want))
}
