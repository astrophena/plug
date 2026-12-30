// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import (
	"strconv"
	"testing"
)

func TestLookupByID(t *testing.T) {
	s := &Schema{
		Methods: []Method{{ID: 1}, {ID: 2, Name: "echo"}},
		Types: []Type{
			{Constructors: []Constructor{{ID: 3}}},
			{Constructors: []Constructor{{ID: 4}, {ID: 5, Name: "message"}}},
		},
	}
	if m, ok := LookupMethod(s, 2); !ok || m.Name != "echo" {
		t.Fatalf("LookupMethod(2) = %q, %t", m.Name, ok)
	}
	if c, ok := LookupConstructor(s, 5); !ok || c.Name != "message" {
		t.Fatalf("LookupConstructor(5) = %q, %t", c.Name, ok)
	}
	for _, schema := range []*Schema{s, nil} {
		if _, ok := LookupMethod(schema, 5); ok {
			t.Fatal("found a constructor as a method")
		}
		if _, ok := LookupConstructor(schema, 2); ok {
			t.Fatal("found a method as a constructor")
		}
	}
}

func BenchmarkLookupMethod(b *testing.B) {
	for _, n := range []int{8, 128, 1024} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s := &Schema{Methods: make([]Method, n)}
			for i := range s.Methods {
				s.Methods[i].ID = uint32(i + 1)
			}
			b.ReportAllocs()
			var id uint32
			for b.Loop() {
				id = id%uint32(n) + 1
				if m, ok := LookupMethod(s, id); !ok || m.ID != id {
					b.Fatalf("missing method %d", id)
				}
			}
		})
	}
}
