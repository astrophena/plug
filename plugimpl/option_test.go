// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plugimpl

import (
	"encoding/json/v2"
	"testing"

	"go.astrophena.name/base/testutil"
)

func TestOptionJSON(t *testing.T) {
	data, err := json.Marshal(struct {
		Absent Option[string] `json:"absent,omitzero"`
		Zero   Option[int64]  `json:"zero,omitzero"`
		False  Option[bool]   `json:"false,omitzero"`
	}{
		Zero:  Some(int64(0)),
		False: Some(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, string(data), `{"zero":0,"false":false}`)

	absent, err := json.Marshal(None[string]())
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, string(absent), "null")

	var decoded Option[string]
	if err := json.Unmarshal([]byte(`"hello"`), &decoded); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, decoded, Some("hello"))

	if err := json.Unmarshal([]byte(` null `), &decoded); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, decoded, None[string]())

	if err := json.Unmarshal([]byte(`123`), &decoded); err == nil {
		t.Fatal("unmarshaled number into Option[string]")
	}
}
