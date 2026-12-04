package resources

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Shadow traffic: hookbase_destination.purpose, hookbase_route.sample_rate and hookbase_route.mode.

func TestDestinationPurpose_SentOnCreateOnlyWhenConfigured(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured types.String
		apiPurpose *string
		want       string
	}{
		{"unset is live", types.StringUnknown(), strp("live"), "live"},
		{"shadow", types.StringValue("shadow"), strp("shadow"), "shadow"},
		{"an API that predates purpose reads as live", types.StringUnknown(), nil, "live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := baseDestination("http")
			dest.URL = "https://shadow-sdk-test.invalid/hook"
			dest.HasSigningSecret = true
			dest.Purpose = tc.apiPurpose
			created := dest
			created.SigningSecret = strp("whsec_created")
			f := &fakeDestinationAPI{t: t, dest: dest, createReply: created}
			r := newTestDestinationResource(t, f)

			plan := newDestinationPlan("http")
			plan.URL = types.StringValue(dest.URL)
			plan.Purpose = tc.configured
			_, got := createDestination(t, r, plan)

			v, sent := f.lastCreate["purpose"]
			if tc.configured.IsUnknown() && sent {
				t.Errorf("create body has purpose = %v, which was not configured", v)
			}
			if !tc.configured.IsUnknown() && v != tc.configured.ValueString() {
				t.Errorf("create body purpose = %v, want %s", v, tc.configured.ValueString())
			}
			if got.Purpose.ValueString() != tc.want {
				t.Errorf("purpose = %v, want %s", got.Purpose, tc.want)
			}
		})
	}
}

func TestDestinationPurpose_NeverSentOnUpdate(t *testing.T) {
	dest := baseDestination("http")
	dest.URL = "https://shadow-sdk-test.invalid/hook"
	dest.Purpose = strp("shadow")
	f := &fakeDestinationAPI{t: t, dest: dest}
	r := newTestDestinationResource(t, f)

	state := newDestinationPlan("http")
	state.ID, state.URL = types.StringValue("dst_1"), types.StringValue(dest.URL)
	state.SigningSecret, state.HasSigningSecret = types.StringNull(), types.BoolValue(false)
	state.Purpose = types.StringValue("shadow")
	state.CreatedAt, state.UpdatedAt = types.StringValue(dest.CreatedAt), types.StringValue(dest.UpdatedAt)
	plan := state
	plan.Name = types.StringValue("renamed")
	f.dest.Name = "renamed"

	resp := resource.UpdateResponse{State: nullStateOf(t, r)}
	r.Update(context.Background(), resource.UpdateRequest{Plan: planOf(t, r, &plan), State: stateOf(t, r, &state)}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %v", resp.Diagnostics)
	}
	if v, ok := f.lastPatch["purpose"]; ok {
		t.Errorf("PATCH carried purpose = %v", v)
	}
	if got := modelOf[DestinationResourceModel](t, resp.State); got.Purpose.ValueString() != "shadow" {
		t.Errorf("purpose = %v, want shadow", got.Purpose)
	}

	// A value this provider version doesn't know reads back as sent.
	f.dest.Purpose = strp("mirror")
	if got := readDestination(t, r, resp.State); got.Purpose.ValueString() != "mirror" {
		t.Errorf("purpose = %v, want mirror", got.Purpose)
	}
}

// purpose plans as the state's value when left out of configuration (no replacement), and a
// configured change replaces the destination.
func TestDestinationPurpose_Plan(t *testing.T) {
	ctx := context.Background()
	r := &DestinationResource{}
	attr := schemaOf(t, r).Attributes["purpose"].(schema.StringAttribute)
	if !attr.Optional || !attr.Computed || attr.Default != nil {
		t.Fatalf("purpose: optional=%v computed=%v default=%v, want Optional+Computed with no default", attr.Optional, attr.Computed, attr.Default)
	}
	state := newDestinationPlan("http")
	state.ID, state.URL, state.Purpose = types.StringValue("dst_1"), types.StringValue("https://x.test"), types.StringValue("shadow")
	st := stateOf(t, r, &state)

	run := func(config, plan types.String) (types.String, bool) {
		req := planmodifier.StringRequest{
			Path: path.Root("purpose"), State: st, Plan: planOf(t, r, &state), StateValue: types.StringValue("shadow"),
			PlanValue: plan, ConfigValue: config,
		}
		resp := &planmodifier.StringResponse{PlanValue: plan}
		for _, m := range attr.PlanModifiers {
			m.PlanModifyString(ctx, req, resp)
			req.PlanValue = resp.PlanValue
		}
		return resp.PlanValue, resp.RequiresReplace
	}
	if v, replace := run(types.StringNull(), types.StringUnknown()); v.ValueString() != "shadow" || replace {
		t.Errorf("unset: plan = %v, replace = %v; want shadow and no replacement", v, replace)
	}
	if v, replace := run(types.StringValue("shadow"), types.StringValue("shadow")); v.ValueString() != "shadow" || replace {
		t.Errorf("unchanged: plan = %v, replace = %v", v, replace)
	}
	if _, replace := run(types.StringValue("live"), types.StringValue("live")); !replace {
		t.Error("shadow to live does not replace the destination")
	}

	check := func(value string) bool {
		resp := &validator.StringResponse{}
		attr.Validators[0].ValidateString(ctx, validator.StringRequest{Path: path.Root("purpose"), ConfigValue: types.StringValue(value)}, resp)
		return !resp.Diagnostics.HasError()
	}
	if !check("live") || !check("shadow") || check("Shadow") || check("mirror") {
		t.Error("purpose validator does not take exactly live and shadow")
	}
}

func TestDestinationDataSource_Purpose(t *testing.T) {
	dest := baseDestination("http")
	dest.Purpose = strp("shadow")
	f := &fakeDestinationAPI{t: t, dest: dest}
	d := &DestinationDataSource{client: testClient(t, f.server())}
	if got := readDataSource[DestinationDataSourceModel](t, d, map[string]string{"id": "dst_1"}); got.Purpose.ValueString() != "shadow" {
		t.Errorf("purpose = %v, want shadow", got.Purpose)
	}
}

// shadowRouteJSON is a GET reply for a route to a shadow destination.
func shadowRouteJSON(rate any) map[string]any {
	route := baseRouteJSON()
	route["mode"] = "shadow"
	route["sampleRate"] = rate
	return route
}

func TestRouteCreate_SampleRate(t *testing.T) {
	t.Run("configured rate is sent and kept", func(t *testing.T) {
		f := &fakeRouteAPI{t: t, route: shadowRouteJSON(0.25)}
		r := &RouteResource{client: testClient(t, f.server())}
		plan := newRoutePlan()
		plan.SampleRate = types.Float64Value(0.25)
		_, got := createRoute(t, r, plan)
		if f.lastCreate["sampleRate"] != 0.25 {
			t.Errorf("create sampleRate = %v, want 0.25", f.lastCreate["sampleRate"])
		}
		if got.SampleRate.ValueFloat64() != 0.25 || got.Mode.ValueString() != "shadow" {
			t.Errorf("sample_rate = %v, mode = %v", got.SampleRate, got.Mode)
		}
	})

	t.Run("unset rate is not sent; a shadow route reads back 1", func(t *testing.T) {
		f := &fakeRouteAPI{t: t, route: shadowRouteJSON(1)}
		r := &RouteResource{client: testClient(t, f.server())}
		_, got := createRoute(t, r, newRoutePlan())
		if v, ok := f.lastCreate["sampleRate"]; ok {
			t.Errorf("create body has sampleRate = %v, which was not configured", v)
		}
		if got.SampleRate.ValueFloat64() != 1 || got.Mode.ValueString() != "shadow" {
			t.Errorf("sample_rate = %v, mode = %v", got.SampleRate, got.Mode)
		}
	})

	t.Run("a live route has a null rate", func(t *testing.T) {
		route := baseRouteJSON()
		route["mode"], route["sampleRate"] = "live", nil
		f := &fakeRouteAPI{t: t, route: route}
		r := &RouteResource{client: testClient(t, f.server())}
		_, got := createRoute(t, r, newRoutePlan())
		if _, ok := f.lastCreate["sampleRate"]; ok {
			t.Error("create body has sampleRate for a live route")
		}
		if !got.SampleRate.IsNull() || got.Mode.ValueString() != "live" {
			t.Errorf("sample_rate = %v, mode = %v; want null and live", got.SampleRate, got.Mode)
		}
	})

	t.Run("an API that predates shadow routes reads as live", func(t *testing.T) {
		f := &fakeRouteAPI{t: t, route: baseRouteJSON()}
		r := &RouteResource{client: testClient(t, f.server())}
		if _, got := createRoute(t, r, newRoutePlan()); !got.SampleRate.IsNull() || got.Mode.ValueString() != "live" {
			t.Errorf("sample_rate = %v, mode = %v; want null and live", got.SampleRate, got.Mode)
		}
	})

	t.Run("a mode this version doesn't know reads back as sent", func(t *testing.T) {
		route := baseRouteJSON()
		route["mode"] = "canary"
		f := &fakeRouteAPI{t: t, route: route}
		r := &RouteResource{client: testClient(t, f.server())}
		if _, got := createRoute(t, r, newRoutePlan()); got.Mode.ValueString() != "canary" {
			t.Errorf("mode = %v, want canary", got.Mode)
		}
	})
}

// The API stores the rate in basis points. A configured rate finer than that keeps its configured
// value while it rounds to the stored one; a rate changed outside Terraform reads back as the API's.
func TestRouteSampleRate_KeepsConfiguredValue(t *testing.T) {
	f := &fakeRouteAPI{t: t, route: shadowRouteJSON(0.3333)}
	r := &RouteResource{client: testClient(t, f.server())}
	plan := newRoutePlan()
	plan.SampleRate = types.Float64Value(0.33333)
	st, got := createRoute(t, r, plan)
	if got.SampleRate.ValueFloat64() != 0.33333 {
		t.Fatalf("sample_rate after create = %v, want the configured 0.33333", got.SampleRate)
	}
	if got := readRoute(t, r, st); got.SampleRate.ValueFloat64() != 0.33333 {
		t.Errorf("sample_rate after refresh = %v, want 0.33333 kept", got.SampleRate)
	}
	f.route["sampleRate"] = 0.5
	if got := readRoute(t, r, st); got.SampleRate.ValueFloat64() != 0.5 {
		t.Errorf("sample_rate after an outside change = %v, want 0.5", got.SampleRate)
	}
}

func TestRouteUpdate_SampleRateSentOnlyWhenConfigured(t *testing.T) {
	f := &fakeRouteAPI{t: t, route: shadowRouteJSON(0.25)}
	r := &RouteResource{client: testClient(t, f.server())}
	plan := newRoutePlan()
	plan.SampleRate = types.Float64Value(0.25)
	st, state := createRoute(t, r, plan)

	// Unset: the plan keeps the state's rate (UseStateForUnknown), and nothing is sent.
	next := state
	next.Name = types.StringValue("renamed")
	config := next
	config.SampleRate = types.Float64Null()
	_, got := updateRouteFrom(t, r, st, next, config)
	if v, ok := f.lastPatch["sampleRate"]; ok {
		t.Errorf("PATCH has sampleRate = %v, which is not configured", v)
	}
	if got.SampleRate.ValueFloat64() != 0.25 || got.Mode.ValueString() != "shadow" {
		t.Errorf("sample_rate = %v, mode = %v", got.SampleRate, got.Mode)
	}

	// Configured: sent.
	next.SampleRate = types.Float64Value(0.5)
	f.route["sampleRate"] = 0.5
	_, got = updateRouteFrom(t, r, st, next, next)
	if f.lastPatch["sampleRate"] != 0.5 {
		t.Errorf("PATCH sampleRate = %v, want 0.5", f.lastPatch["sampleRate"])
	}
	if got.SampleRate.ValueFloat64() != 0.5 {
		t.Errorf("sample_rate = %v, want 0.5", got.SampleRate)
	}

	// State from before shadow routes, not refreshed (-refresh=false): the planned nulls stand.
	old := state
	old.SampleRate, old.Mode = types.Float64Null(), types.StringNull()
	next = old
	next.Name = types.StringValue("renamed again")
	if _, got := updateRouteFrom(t, r, stateOf(t, r, &old), next, next); !got.SampleRate.IsNull() || !got.Mode.IsNull() {
		t.Errorf("sample_rate = %v, mode = %v; want the planned nulls", got.SampleRate, got.Mode)
	}
}

func TestRouteSampleRate_Schema(t *testing.T) {
	ctx := context.Background()
	r := &RouteResource{}
	attrs := schemaOf(t, r).Attributes
	rate := attrs["sample_rate"].(schema.Float64Attribute)
	if !rate.Optional || !rate.Computed || rate.Default != nil {
		t.Errorf("sample_rate: optional=%v computed=%v default=%v, want Optional+Computed with no default", rate.Optional, rate.Computed, rate.Default)
	}
	check := func(v float64) bool {
		resp := &validator.Float64Response{}
		rate.Validators[0].ValidateFloat64(ctx, validator.Float64Request{Path: path.Root("sample_rate"), ConfigValue: types.Float64Value(v)}, resp)
		return !resp.Diagnostics.HasError()
	}
	for _, ok := range []float64{0.0001, 0.25, 1} {
		if !check(ok) {
			t.Errorf("sample_rate %v refused", ok)
		}
	}
	for _, bad := range []float64{0, 0.00009, 1.0001, -0.5} {
		if check(bad) {
			t.Errorf("sample_rate %v accepted", bad)
		}
	}

	mode := attrs["mode"].(schema.StringAttribute)
	if mode.Optional || !mode.Computed {
		t.Errorf("mode: optional=%v computed=%v, want read-only", mode.Optional, mode.Computed)
	}
}

func TestSampleRateToState(t *testing.T) {
	api := func(v float64) *float64 { return &v }
	cases := []struct {
		name  string
		prior types.Float64
		api   *float64
		want  types.Float64
	}{
		{"live route", types.Float64Value(0.5), nil, types.Float64Null()},
		{"same rate", types.Float64Value(0.25), api(0.25), types.Float64Value(0.25)},
		{"finer than a basis point", types.Float64Value(0.33333), api(0.3333), types.Float64Value(0.33333)},
		// The API's Math.round(0.12345 * 10000) is 1235; Go's math.Round agrees on the same float64.
		{"rounds half up", types.Float64Value(0.12345), api(0.1235), types.Float64Value(0.12345)},
		{"rounds like the API's float64", types.Float64Value(0.00015), api(0.0002), types.Float64Value(0.0002)},
		{"drift", types.Float64Value(0.25), api(0.3), types.Float64Value(0.3)},
		{"import", types.Float64Null(), api(1), types.Float64Value(1)},
		{"unknown", types.Float64Unknown(), api(1), types.Float64Value(1)},
	}
	for _, tc := range cases {
		if got := sampleRateToState(tc.prior, tc.api); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRouteDataSource_ShadowFields(t *testing.T) {
	f := &fakeRouteAPI{t: t, route: shadowRouteJSON(0.25)}
	d := &RouteDataSource{client: testClient(t, f.server())}
	got := readDataSource[RouteDataSourceModel](t, d, map[string]string{"id": "rt_1"})
	if got.Mode.ValueString() != "shadow" || got.SampleRate.ValueFloat64() != 0.25 {
		t.Errorf("mode = %v, sample_rate = %v", got.Mode, got.SampleRate)
	}

	live := baseRouteJSON()
	live["mode"], live["sampleRate"] = "live", nil
	f.route = live
	got = readDataSource[RouteDataSourceModel](t, d, map[string]string{"id": "rt_1"})
	if got.Mode.ValueString() != "live" || !got.SampleRate.IsNull() {
		t.Errorf("live route: mode = %v, sample_rate = %v", got.Mode, got.SampleRate)
	}
}
