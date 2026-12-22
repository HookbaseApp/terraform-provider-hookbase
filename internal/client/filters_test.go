package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// GET returns isActive. A filter without it, or with null (the API counts a NULL column as on),
// is on.
func TestFilterActive(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"id":"flt_1","isActive":true}`, true},
		{`{"id":"flt_1","isActive":false}`, false},
		{`{"id":"flt_1","isActive":null}`, true},
		{`{"id":"flt_1"}`, true},
	} {
		var f Filter
		if err := json.Unmarshal([]byte(tc.body), &f); err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		if got := f.Active(); got != tc.want {
			t.Errorf("%s: Active() = %v, want %v", tc.body, got, tc.want)
		}
	}
}

// PATCH answers {success:true} with no filter. UpdateFilter sends isActive only when set, and
// false is sent as false rather than dropped.
func TestUpdateFilterSendsIsActive(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/organizations/org-1/filters/flt_1" {
			t.Errorf("request %s %s, want PATCH /api/organizations/org-1/filters/flt_1", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, OrganizationID: "org-1", APIKey: "key", HTTPClient: srv.Client()}

	off := false
	if err := c.UpdateFilter(context.Background(), "flt_1", UpdateFilterRequest{IsActive: &off}); err != nil {
		t.Fatalf("UpdateFilter: %v", err)
	}
	name := "renamed"
	if err := c.UpdateFilter(context.Background(), "flt_1", UpdateFilterRequest{Name: &name}); err != nil {
		t.Fatalf("UpdateFilter: %v", err)
	}

	if len(bodies) != 2 {
		t.Fatalf("got %d requests, want 2", len(bodies))
	}
	if v, ok := bodies[0]["isActive"]; !ok || v != false || len(bodies[0]) != 1 {
		t.Errorf("first body = %v, want {isActive: false}", bodies[0])
	}
	if _, sent := bodies[1]["isActive"]; sent {
		t.Errorf("second body = %v, want no isActive", bodies[1])
	}
}

// POST takes no isActive: the API creates every filter on and refuses isActive: false.
func TestCreateFilterRequestHasNoIsActive(t *testing.T) {
	b, err := json.Marshal(CreateFilterRequest{Name: "f", Conditions: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if _, sent := m["isActive"]; sent {
		t.Errorf("create body = %s, want no isActive", b)
	}
}
