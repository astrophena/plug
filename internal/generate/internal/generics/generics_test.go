// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package generics_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/generate/internal/generics"
	httpclient "go.astrophena.name/plug/internal/generate/internal/generics/httpclient"
	"go.astrophena.name/plug/plughttp"
)

func newTestServer(t *testing.T) *plug.Server {
	t.Helper()

	srv, err := plug.NewServer(&generics.Schema, plug.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = generics.RegisterHandlers(srv, generics.Handlers{
		ListItems: func(_ context.Context, req generics.ListItemsRequest) (generics.Page[generics.Item], error) {
			if cur, ok := req.Cursor.Value(); ok && cur == "missing" {
				return generics.Page[generics.Item]{}, &generics.NotFound{ID: "missing"}
			}
			created := time.Date(2026, 4, 15, 12, 30, 45, 123456789, time.UTC)
			if since, ok := req.Since.Value(); ok {
				created = since.UTC()
			}
			return generics.Page[generics.Item]{
				Items: []generics.Item{
					{
						ID:        42,
						CreatedAt: created,
						Labels:    map[string]string{"env": "prod"},
						Choices: map[generics.ItemID]generics.Choice{
							1: &generics.Left{Label: "a"},
							2: &generics.Right{},
						},
						UpdatedAt: plug.Some(created.Add(time.Minute)),
					},
				},
				Next: plug.Some(generics.Cursor("next-1")),
			}, nil
		},
		Inspect: func(_ context.Context, req generics.InspectRequest) (generics.Page[generics.Result[generics.Choice, string]], error) {
			if len(req.Dict.Entries) == 0 {
				return generics.Page[generics.Result[generics.Choice, string]]{}, &generics.BadRequest{Message: "empty dict"}
			}
			return req.Page, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestNativeRPC(t *testing.T) {
	srv := newTestServer(t)
	cConn, sConn := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- srv.ServeConn(t.Context(), sConn)
	}()

	raw, err := plug.DialFunc(t.Context(), func(context.Context) (net.Conn, error) {
		return cConn, nil
	}, &generics.Schema, plug.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	client := generics.NewClient(raw)
	defer func() {
		client.Close()
		<-done
	}()

	ts := time.Date(2026, 5, 1, 10, 20, 30, 500, time.FixedZone("UTC+2", 2*3600))
	page, err := client.ListItems(t.Context(), generics.ListItemsRequest{
		Since: plug.Some(ts),
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, len(page.Items), 1)
	testutil.AssertEqual(t, page.Items[0].CreatedAt, ts.UTC())
	testutil.AssertEqual(t, page.Items[0].Labels, map[string]string{"env": "prod"})
	testutil.AssertEqual(t, page.Items[0].Choices, map[generics.ItemID]generics.Choice{
		1: &generics.Left{Label: "a"},
		2: &generics.Right{},
	})

	wantPage := generics.Page[generics.Result[generics.Choice, string]]{
		Items: []generics.Result[generics.Choice, string]{
			&generics.Ok[generics.Choice, string]{Value: &generics.Left{Label: "nested"}},
			&generics.Err[generics.Choice, string]{Detail: "boom"},
		},
		Next: plug.Some(generics.Cursor("c2")),
	}
	gotPage, err := client.Inspect(t.Context(), generics.InspectRequest{
		Page: wantPage,
		Dict: generics.Dict[generics.ItemID, generics.Choice]{
			Entries: map[generics.ItemID]generics.Choice{
				7: &generics.Right{},
			},
		},
		At: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, gotPage, wantPage)

	_, err = client.ListItems(t.Context(), generics.ListItemsRequest{
		Cursor: plug.Some(generics.Cursor("missing")),
	})
	var nf *generics.NotFound
	if !errors.As(err, &nf) || nf.ID != "missing" {
		t.Fatalf("err = %v, want *NotFound{ID: missing}", err)
	}
}

func TestHTTPClientAndServer(t *testing.T) {
	srv := newTestServer(t)
	api, err := plughttp.New(srv, generics.HTTPRoutes(srv), plughttp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	tsrv := httptest.NewServer(api)
	defer tsrv.Close()

	client := httpclient.NewClient(tsrv.URL, httpclient.WithHTTPClient(tsrv.Client()))

	ts := time.Date(2026, 6, 7, 8, 9, 10, 987654321, time.UTC)
	page, err := client.ListItems(t.Context(), httpclient.ListItemsRequest{
		Since: httpclient.Some(ts),
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, len(page.Items), 1)
	testutil.AssertEqual(t, page.Items[0].CreatedAt, ts)
	testutil.AssertEqual(t, page.Items[0].Labels, map[string]string{"env": "prod"})
	testutil.AssertEqual(t, page.Items[0].Choices, map[httpclient.ItemID]httpclient.Choice{
		1: &httpclient.Left{Label: "a"},
		2: &httpclient.Right{},
	})

	wantNested := httpclient.Page[httpclient.Result[httpclient.Choice, string]]{
		Items: []httpclient.Result[httpclient.Choice, string]{
			&httpclient.Ok[httpclient.Choice, string]{Value: &httpclient.Left{Label: "http"}},
			&httpclient.Err[httpclient.Choice, string]{Detail: "fail"},
		},
		Next: httpclient.Some(httpclient.Cursor("c3")),
	}
	gotNested, err := client.Inspect(t.Context(), httpclient.InspectRequest{
		Page: wantNested,
		Dict: httpclient.Dict[httpclient.ItemID, httpclient.Choice]{
			Entries: map[httpclient.ItemID]httpclient.Choice{
				9: &httpclient.Right{},
			},
		},
		At: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, gotNested, wantNested)

	// Invalid time query parameter rejected with 400.
	resp, err := tsrv.Client().Get(tsrv.URL + "/items?since=not-a-time")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	testutil.AssertEqual(t, resp.StatusCode, http.StatusBadRequest)

	// Invalid integer map key rejected with 400.
	resp, err = tsrv.Client().Post(tsrv.URL+"/inspect", "application/json", strings.NewReader(`{
		"page": {"items": []},
		"dict": {"entries": {"not-an-int": {"type": "right"}}},
		"at": "2026-06-07T08:09:10Z"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	testutil.AssertEqual(t, resp.StatusCode, http.StatusBadRequest)
}

func TestDirectGenericJSON(t *testing.T) {
	want := generics.Page[generics.Choice]{
		Items: []generics.Choice{
			&generics.Left{Label: "direct"},
			&generics.Right{},
		},
		Next: plug.Some(generics.Cursor("end")),
	}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got generics.Page[generics.Choice]
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, got, want)
}
