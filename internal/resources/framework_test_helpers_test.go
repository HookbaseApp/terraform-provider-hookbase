package resources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

// Schema-generic versions of the source test helpers, for the other resources' unit tests.

func schemaOf(t *testing.T, r resource.Resource) schema.Schema {
	t.Helper()
	var resp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	return resp.Schema
}

func nullStateOf(t *testing.T, r resource.Resource) tfsdk.State {
	t.Helper()
	s := schemaOf(t, r)
	return tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
}

func planOf(t *testing.T, r resource.Resource, m any) tfsdk.Plan {
	t.Helper()
	s := schemaOf(t, r)
	plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
	if d := plan.Set(context.Background(), m); d.HasError() {
		t.Fatalf("plan.Set: %v", d)
	}
	return plan
}

// configOf is the configuration a model's plan comes from: m with its unknown values null, as an
// attribute left out of configuration is (Terraform resolves every config value before apply).
func configOf(t *testing.T, r resource.Resource, m any) tfsdk.Config {
	t.Helper()
	plan := planOf(t, r, m)
	raw, err := tftypes.Transform(plan.Raw, func(_ *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if !v.IsKnown() {
			return tftypes.NewValue(v.Type(), nil), nil
		}
		return v, nil
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return tfsdk.Config{Schema: plan.Schema, Raw: raw}
}

func stateOf(t *testing.T, r resource.Resource, m any) tfsdk.State {
	t.Helper()
	st := nullStateOf(t, r)
	if d := st.Set(context.Background(), m); d.HasError() {
		t.Fatalf("state.Set: %v", d)
	}
	return st
}

// modelOf reads a state back into a model and fails if any value is still unknown, which
// Terraform rejects after apply.
func modelOf[M any](t *testing.T, st tfsdk.State) M {
	t.Helper()
	var m M
	if d := st.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("state.Get: %v", d)
	}
	if !st.Raw.IsFullyKnown() {
		t.Fatal("state has unknown values after the operation")
	}
	return m
}

// testClient points a client at srv, closing it when the test ends.
func testClient(t *testing.T, srv *httptest.Server) *client.Client {
	t.Helper()
	t.Cleanup(srv.Close)
	return &client.Client{BaseURL: srv.URL, OrganizationID: "org-1", APIKey: "key", HTTPClient: srv.Client()}
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// toJSONMap marshals v and reads it back as a generic map: the JSON body a request struct sends.
func toJSONMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// readDataSource runs a data source's Read with the given string attributes configured (the rest
// null) and returns the state it sets.
func readDataSource[M any](t *testing.T, d datasource.DataSource, set map[string]string) M {
	t.Helper()
	ctx := context.Background()
	var sresp datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &sresp)
	typ := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range typ.AttributeTypes {
		if v, ok := set[name]; ok {
			vals[name] = tftypes.NewValue(tftypes.String, v)
		} else {
			vals[name] = tftypes.NewValue(at, nil)
		}
	}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: sresp.Schema, Raw: tftypes.NewValue(typ, nil)}}
	d.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: sresp.Schema, Raw: tftypes.NewValue(typ, vals)}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read: %v", resp.Diagnostics)
	}
	return modelOf[M](t, resp.State)
}
