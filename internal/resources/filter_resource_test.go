package resources

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

// fakeFilterAPI answers the filter endpoints in the API's shapes: POST refuses isActive: false and
// answers the new filter without timestamps, PATCH applies isActive and answers {success:true}
// only, and GET answers the stored filter. patchStatus and getStatus make PATCH and GET of the
// filter fail.
type fakeFilterAPI struct {
	t           *testing.T
	filter      client.Filter // what GET answers
	patchStatus int
	getStatus   int
	calls       []string
	lastCreate  map[string]any
	patches     []map[string]any
}

func (f *fakeFilterAPI) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/api/organizations/org-1")
		f.calls = append(f.calls, r.Method+" "+p)
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost && p == "/filters":
			f.lastCreate = map[string]any{}
			_ = json.Unmarshal(body, &f.lastCreate)
			if f.lastCreate["isActive"] == false {
				writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "A filter is created active; turn it off with PATCH"})
				return
			}
			on := true
			reply := f.filter
			reply.IsActive, reply.CreatedAt, reply.UpdatedAt = &on, "", ""
			writeTestJSON(w, http.StatusOK, map[string]any{"filter": reply})
		case r.Method == http.MethodGet && p == "/filters":
			writeTestJSON(w, http.StatusOK, map[string]any{
				"filters":    []client.Filter{f.filter},
				"pagination": map[string]any{"total": 1, "page": 1, "pageSize": 100},
			})
		case r.Method == http.MethodGet && p == "/filters/"+f.filter.ID:
			if f.getStatus != 0 {
				writeTestJSON(w, f.getStatus, map[string]any{"error": "Forbidden"})
				return
			}
			writeTestJSON(w, http.StatusOK, map[string]any{"filter": f.filter})
		case r.Method == http.MethodPatch && p == "/filters/"+f.filter.ID:
			patch := map[string]any{}
			_ = json.Unmarshal(body, &patch)
			f.patches = append(f.patches, patch)
			if f.patchStatus != 0 {
				writeTestJSON(w, f.patchStatus, map[string]any{"error": "Forbidden"})
				return
			}
			if v, ok := patch["isActive"].(bool); ok {
				f.filter.IsActive = &v
			}
			f.filter.UpdatedAt = "2026-12-22T01:00:00Z"
			writeTestJSON(w, http.StatusOK, map[string]any{"success": true})
		default:
			f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		}
	}))
}

const testFilterConditions = `[{"field":"type","operator":"equals","value":"order.created"}]`

func baseFilter() client.Filter {
	on := true
	return client.Filter{
		ID: "flt_1", OrganizationID: "org-1", Name: "orders", Slug: "orders",
		Conditions: json.RawMessage(testFilterConditions), Logic: "AND", IsActive: &on,
		CreatedAt: "2026-12-22T00:00:00Z", UpdatedAt: "2026-12-22T00:00:00Z",
	}
}

func newTestFilterResource(t *testing.T, f *fakeFilterAPI) *FilterResource {
	t.Helper()
	return &FilterResource{client: testClient(t, f.server())}
}

// newFilterPlan is a create plan as Terraform builds it: is_active and logic take their defaults
// unless configured, and the computed attributes are unknown.
func newFilterPlan(isActive bool) FilterResourceModel {
	return FilterResourceModel{
		ID:          types.StringUnknown(),
		Name:        types.StringValue("orders"),
		Slug:        types.StringUnknown(),
		Description: types.StringNull(),
		Conditions:  types.StringValue(testFilterConditions),
		Logic:       types.StringValue("AND"),
		IsActive:    types.BoolValue(isActive),
		CreatedAt:   types.StringUnknown(),
		UpdatedAt:   types.StringUnknown(),
	}
}

func createFilter(t *testing.T, r *FilterResource, plan FilterResourceModel) resource.CreateResponse {
	t.Helper()
	resp := resource.CreateResponse{State: nullStateOf(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: planOf(t, r, &plan)}, &resp)
	return resp
}

func TestFilterSchema_IsActiveDefaultsToTrue(t *testing.T) {
	a, ok := schemaOf(t, &FilterResource{}).Attributes["is_active"].(schema.BoolAttribute)
	if !ok {
		t.Fatal("is_active is not a bool attribute")
	}
	if !a.Optional || !a.Computed || a.Default == nil {
		t.Fatalf("is_active optional=%v computed=%v default=%v, want optional, computed, with a default", a.Optional, a.Computed, a.Default)
	}
	var resp defaults.BoolResponse
	a.Default.DefaultBool(context.Background(), defaults.BoolRequest{}, &resp)
	if !resp.PlanValue.ValueBool() {
		t.Errorf("is_active default = %v, want true", resp.PlanValue)
	}
	for _, word := range []string{"filter_id", "filter_conditions", "every event"} {
		if !strings.Contains(a.Description, word) {
			t.Errorf("is_active description does not mention %q: %s", word, a.Description)
		}
	}
}

// A filter left on (the default) is one POST and the read-back: no PATCH, and no isActive in the
// create body.
func TestFilterCreate_OnByDefault(t *testing.T) {
	f := &fakeFilterAPI{t: t, filter: baseFilter()}
	r := newTestFilterResource(t, f)

	resp := createFilter(t, r, newFilterPlan(true))
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	got := modelOf[FilterResourceModel](t, resp.State)
	if !got.IsActive.ValueBool() || got.ID.ValueString() != "flt_1" || got.CreatedAt.ValueString() == "" {
		t.Errorf("is_active = %v, id = %v, created_at = %v", got.IsActive, got.ID, got.CreatedAt)
	}
	if want := []string{"POST /filters", "GET /filters/flt_1"}; strings.Join(f.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if _, sent := f.lastCreate["isActive"]; sent {
		t.Errorf("create body = %v, want no isActive", f.lastCreate)
	}
}

// POST refuses isActive: false, so a filter configured off is created, then turned off with a
// PATCH that carries only isActive, then read back.
func TestFilterCreate_OffIsCreatedThenTurnedOff(t *testing.T) {
	f := &fakeFilterAPI{t: t, filter: baseFilter()}
	r := newTestFilterResource(t, f)

	resp := createFilter(t, r, newFilterPlan(false))
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	got := modelOf[FilterResourceModel](t, resp.State)
	if got.IsActive.ValueBool() {
		t.Error("is_active = true after create, want false")
	}
	if want := []string{"POST /filters", "PATCH /filters/flt_1", "GET /filters/flt_1"}; strings.Join(f.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if len(f.patches) != 1 || len(f.patches[0]) != 1 || f.patches[0]["isActive"] != false {
		t.Errorf("patches = %v, want one {isActive: false}", f.patches)
	}
	if got.UpdatedAt.ValueString() != "2026-12-22T01:00:00Z" {
		t.Errorf("updated_at = %v, want the value read back after the PATCH", got.UpdatedAt)
	}
}

// If turning the new filter off fails, it exists and is on. It stays in state with the error
// (Terraform records it as tainted and replaces it on the next apply), with is_active true and no
// unknown values, rather than being left out of state with its slug taken.
func TestFilterCreate_TurnOffFailureKeepsFilterInState(t *testing.T) {
	f := &fakeFilterAPI{t: t, filter: baseFilter(), patchStatus: http.StatusForbidden}
	r := newTestFilterResource(t, f)

	resp := createFilter(t, r, newFilterPlan(false))
	if !resp.Diagnostics.HasError() {
		t.Fatal("Create succeeded though the PATCH failed")
	}
	if d := resp.Diagnostics.Errors()[0]; !strings.Contains(d.Detail(), "403") || !strings.Contains(d.Detail(), "tainted") {
		t.Errorf("error = %q: %q, want it to name the 403 and say the filter is kept as tainted", d.Summary(), d.Detail())
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("the created filter was left out of state")
	}
	got := modelOf[FilterResourceModel](t, resp.State)
	if got.ID.ValueString() != "flt_1" || !got.IsActive.ValueBool() || got.CreatedAt.ValueString() == "" {
		t.Errorf("id = %v, is_active = %v, created_at = %v; want flt_1, true (the API's state) and the read-back timestamp",
			got.ID, got.IsActive, got.CreatedAt)
	}

	// If the read-back fails too, the create reply fills the state; it has no timestamps, which are
	// null rather than unknown.
	f.calls, f.getStatus = nil, http.StatusForbidden
	resp = createFilter(t, r, newFilterPlan(false))
	if !resp.Diagnostics.HasError() || resp.State.Raw.IsNull() {
		t.Fatalf("diagnostics = %v, state null = %v; want an error and the filter in state", resp.Diagnostics, resp.State.Raw.IsNull())
	}
	got = modelOf[FilterResourceModel](t, resp.State)
	if got.ID.ValueString() != "flt_1" || !got.IsActive.ValueBool() || !got.CreatedAt.IsNull() || !got.UpdatedAt.IsNull() {
		t.Errorf("id = %v, is_active = %v, created_at = %v, updated_at = %v; want flt_1, true, null, null",
			got.ID, got.IsActive, got.CreatedAt, got.UpdatedAt)
	}
}

// Update sends isActive (with the rest of the configuration) and reads the filter back, since
// PATCH answers {success:true} only. Mapping that reply used to write an empty id and name into
// state, so every in-place update failed.
func TestFilterUpdate_SendsIsActiveAndReadsBack(t *testing.T) {
	f := &fakeFilterAPI{t: t, filter: baseFilter()}
	r := newTestFilterResource(t, f)
	created := createFilter(t, r, newFilterPlan(true))
	if created.Diagnostics.HasError() {
		t.Fatalf("Create: %v", created.Diagnostics)
	}
	prior := modelOf[FilterResourceModel](t, created.State)

	for _, on := range []bool{false, true} {
		plan := prior
		plan.IsActive = types.BoolValue(on)
		f.patches = nil
		resp := resource.UpdateResponse{State: nullStateOf(t, r)}
		r.Update(context.Background(), resource.UpdateRequest{Plan: planOf(t, r, &plan), State: stateOf(t, r, &prior)}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update to %v: %v", on, resp.Diagnostics)
		}
		got := modelOf[FilterResourceModel](t, resp.State)
		if got.IsActive.ValueBool() != on || got.ID.ValueString() != "flt_1" || got.Name.ValueString() != "orders" {
			t.Errorf("after update to %v: is_active = %v, id = %v, name = %v", on, got.IsActive, got.ID, got.Name)
		}
		if got.UpdatedAt.ValueString() != "2026-12-22T01:00:00Z" {
			t.Errorf("updated_at = %v, want the re-read value", got.UpdatedAt)
		}
		if len(f.patches) != 1 || f.patches[0]["isActive"] != on || f.patches[0]["conditions"] == nil {
			t.Errorf("patches = %v, want one with isActive %v and the conditions", f.patches, on)
		}
		prior = got
	}
}

// A description removed from configuration is cleared ("" is stored as none); one never set is
// not sent.
func TestBuildUpdateFilterRequest_Description(t *testing.T) {
	plan, state := newFilterPlan(true), newFilterPlan(true)
	state.Description = types.StringValue("old")
	if got := buildUpdateFilterRequest(&plan, &state); got.Description == nil || *got.Description != "" {
		t.Errorf("removed description sent as %v, want \"\"", got.Description)
	}
	state.Description = types.StringNull()
	if got := buildUpdateFilterRequest(&plan, &state); got.Description != nil {
		t.Errorf("unset description sent as %q, want not sent", *got.Description)
	}
	plan.Description = types.StringValue("new")
	got := buildUpdateFilterRequest(&plan, &state)
	if got.Description == nil || *got.Description != "new" || got.IsActive == nil || !*got.IsActive {
		t.Errorf("description = %v, isActive = %v; want \"new\" and true", got.Description, got.IsActive)
	}
}

// Import reads is_active from the API. A filter without isActive (an API from before it was
// writable) imports as on.
func TestFilterImport_ReadsIsActive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		isActive *bool
		want     bool
	}{
		{"off", ptr(false), false},
		{"on", ptr(true), true},
		{"missing", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := baseFilter()
			filter.IsActive = tc.isActive
			f := &fakeFilterAPI{t: t, filter: filter}
			r := newTestFilterResource(t, f)

			ctx := context.Background()
			imp := resource.ImportStateResponse{State: nullStateOf(t, r)}
			r.ImportState(ctx, resource.ImportStateRequest{ID: "flt_1"}, &imp)
			if imp.Diagnostics.HasError() {
				t.Fatalf("ImportState: %v", imp.Diagnostics)
			}
			resp := resource.ReadResponse{State: tfsdk.State{Schema: imp.State.Schema, Raw: imp.State.Raw.Copy()}}
			r.Read(ctx, resource.ReadRequest{State: imp.State}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Read: %v", resp.Diagnostics)
			}
			got := modelOf[FilterResourceModel](t, resp.State)
			if got.IsActive.ValueBool() != tc.want || got.Slug.ValueString() != "orders" {
				t.Errorf("is_active = %v, slug = %v; want %v and orders", got.IsActive, got.Slug, tc.want)
			}
		})
	}
}

// The data source exposes is_active, by id and by slug (the slug lookup reads the list).
func TestFilterDataSource_IsActive(t *testing.T) {
	filter := baseFilter()
	filter.IsActive = ptr(false)
	f := &fakeFilterAPI{t: t, filter: filter}
	d := &FilterDataSource{client: testClient(t, f.server())}

	if got := readDataSource[FilterDataSourceModel](t, d, map[string]string{"id": "flt_1"}); got.IsActive.ValueBool() {
		t.Error("by id: is_active = true, want false")
	}
	if got := readDataSource[FilterDataSourceModel](t, d, map[string]string{"slug": "orders"}); got.IsActive.ValueBool() {
		t.Error("by slug: is_active = true, want false")
	}
	f.filter.IsActive = nil
	if got := readDataSource[FilterDataSourceModel](t, d, map[string]string{"id": "flt_1"}); !got.IsActive.ValueBool() {
		t.Error("without isActive: is_active = false, want true")
	}
}
