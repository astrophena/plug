// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package names

import (
	"testing"

	"go.astrophena.name/base/testutil"
)

func TestGo(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"camel":      {in: "getUser", want: "GetUser"},
		"snake":      {in: "sql_error", want: "SQLError"},
		"prefix":     {in: "httpPath", want: "HTTPPath"},
		"initialism": {in: "id", want: "ID"},
		"qualified":  {in: "user.read", want: "UserRead"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			testutil.AssertEqual(t, Go(tc.in), tc.want)
		})
	}
}

func TestTypeScriptMethod(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"simple":        {in: "greeter.getUser", want: "getUser"},
		"initialism":    {in: "service.id", want: "id"},
		"leading init":  {in: "service.qrCode", want: "qrCode"},
		"trailing init": {in: "service.getUserID", want: "getUserID"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			testutil.AssertEqual(t, TypeScriptMethod(tc.in), tc.want)
		})
	}
}
