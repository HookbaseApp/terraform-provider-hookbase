package resources

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

const testProviderKey = "rk_test_51TerraformNeverStoresThis"

// fakeConnectionAPI stands in for the four connection endpoints of source src_1.
type fakeConnectionAPI struct {
	t          *testing.T
	mu         sync.Mutex
	conn       *client.SourceConnection // the stored connection; nil when not connected
	warnings   []string
	putStatus  int    // answers PUT with this error status when non-zero
	putCode    string // and this code
	connectOK  bool   // a PUT that errors still connects (CONNECT_OUTCOME_UNKNOWN)
	deleteBody map[string]any
	calls      []string
	bodies     []map[string]any
}

func (f *fakeConnectionAPI) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/organizations/org-1")
		f.calls = append(f.calls, r.Method+" "+p)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.bodies = append(f.bodies, body)
		if p != "/sources/src_1/connection" {
			writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "Source not found"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeTestJSON(w, http.StatusOK, map[string]any{"connection": f.conn})
		case http.MethodPut:
			made := &client.SourceConnection{
				ID: "conn_1", Provider: body["provider"].(string), Environment: "test", Status: "active",
				CredentialHint: "rk_test_…This", Events: []string{"*"}, ReconcileEnabled: true,
				RemoteID: strp("we_1"), AccountLabel: strp("Stripe (test mode)"),
			}
			if ev, ok := body["events"].([]any); ok {
				made.Events = nil
				for _, e := range ev {
					made.Events = append(made.Events, e.(string))
				}
			}
			if f.putStatus != 0 {
				if f.connectOK {
					f.conn = made
				}
				writeTestJSON(w, f.putStatus, map[string]any{"error": "connect failed", "code": f.putCode})
				return
			}
			f.conn = made
			writeTestJSON(w, http.StatusCreated, map[string]any{"connection": made, "warnings": f.warnings})
		case http.MethodPatch:
			if f.conn == nil {
				writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "not connected"})
				return
			}
			if v, ok := body["reconcileEnabled"].(bool); ok {
				f.conn.ReconcileEnabled = v
			}
			if _, ok := body["credential"]; ok {
				f.conn.CredentialHint = "rk_test_…new1"
			}
			writeTestJSON(w, http.StatusOK, map[string]any{"connection": f.conn})
		case http.MethodDelete:
			if f.conn == nil {
				writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "not connected"})
				return
			}
			f.conn = nil
			body := f.deleteBody
			if body == nil {
				body = map[string]any{"success": true, "remoteRemoved": true, "retrying": false, "message": nil}
			}
			writeTestJSON(w, http.StatusOK, body)
		}
	}))
}

func (f *fakeConnectionAPI) resource(t *testing.T) *SourceConnectionResource {
	t.Helper()
	return &SourceConnectionResource{client: testClient(t, f.server())}
}

func (f *fakeConnectionAPI) count(call string) int {
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// plannedConnection is the plan for a stripe connection with only the required attributes set:
// write-only credential_wo is null in every plan, and the computed values are unknown.
func plannedConnection() SourceConnectionResourceModel {
	return SourceConnectionResourceModel{
		ID:                  types.StringUnknown(),
		SourceID:            types.StringValue("src_1"),
		ProviderType:        types.StringValue("stripe"),
		CredentialWO:        types.StringNull(),
		CredentialWOVersion: types.Int64Null(),
		Events:              types.ListUnknown(types.StringType),
		GithubRepository:    types.StringNull(),
		GithubOrganization:  types.StringNull(),
		ReconcileEnabled:    types.BoolUnknown(),
		Environment:         types.StringUnknown(),
		Status:              types.StringUnknown(),
		CredentialHint:      types.StringUnknown(),
		CredentialExpiresAt: types.StringUnknown(),
		AccountLabel:        types.StringUnknown(),
		RemoteID:            types.StringUnknown(),
	}
}

// connectionConfig is the configuration behind a plan: the key is there, unknowns are null.
func connectionConfig(t *testing.T, r *SourceConnectionResource, plan SourceConnectionResourceModel, key string) tfsdk.Config {
	t.Helper()
	cfg := plan
	cfg.CredentialWO = types.StringValue(key)
	return configOf(t, r, &cfg)
}

func createConnection(t *testing.T, r *SourceConnectionResource, plan SourceConnectionResourceModel, key string) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	resp := resource.CreateResponse{State: nullStateOf(t, r)}
	r.Create(context.Background(), resource.CreateRequest{
		Plan: planOf(t, r, &plan), Config: connectionConfig(t, r, plan, key),
	}, &resp)
	return resp.State, resp.Diagnostics
}

func TestSourceConnectionSchema(t *testing.T) {
	r := &SourceConnectionResource{}
	s := schemaOf(t, r)
	if d := s.ValidateImplementation(context.Background()); d.HasError() {
		t.Fatalf("schema: %v", d)
	}
	cred := s.Attributes["credential_wo"].(schema.StringAttribute)
	if !cred.WriteOnly || !cred.Sensitive || !cred.Required {
		t.Errorf("credential_wo: write-only=%v sensitive=%v required=%v", cred.WriteOnly, cred.Sensitive, cred.Required)
	}
}

func TestSourceConnectionCreate(t *testing.T) {
	f := &fakeConnectionAPI{t: t, warnings: []string{"Another webhook delivers to this source."}}
	r := f.resource(t)
	st, diags := createConnection(t, r, plannedConnection(), testProviderKey)
	if diags.HasError() {
		t.Fatalf("Create: %v", diags)
	}
	if diags.WarningsCount() != 1 {
		t.Errorf("warnings = %v, want the API's one", diags)
	}
	got := modelOf[SourceConnectionResourceModel](t, st)
	if got.ID.ValueString() != "conn_1" || got.Environment.ValueString() != "test" || got.RemoteID.ValueString() != "we_1" ||
		!got.ReconcileEnabled.ValueBool() || got.CredentialHint.ValueString() != "rk_test_…This" {
		t.Errorf("state = %+v", got)
	}
	if !got.CredentialWO.IsNull() {
		t.Errorf("credential_wo in state: %v", got.CredentialWO)
	}
	if strings.Contains(st.Raw.String(), testProviderKey) {
		t.Error("the key is in state")
	}
	var events []string
	got.Events.ElementsAs(context.Background(), &events, false)
	if len(events) != 1 || events[0] != "*" {
		t.Errorf("events = %v, want the API's [*]", events)
	}
	put := f.bodies[1]
	if f.calls[1] != "PUT /sources/src_1/connection" || put["credential"] != testProviderKey || put["provider"] != "stripe" {
		t.Errorf("calls = %v, PUT body = %v", f.calls, put)
	}
	if _, ok := put["events"]; ok {
		t.Errorf("PUT body has events though none were configured: %v", put)
	}
}

func TestSourceConnectionCreate_RecoveryOffIsPatchedAfterConnect(t *testing.T) {
	f := &fakeConnectionAPI{t: t}
	plan := plannedConnection()
	plan.ReconcileEnabled = types.BoolValue(false)
	plan.Events, _ = types.ListValueFrom(context.Background(), types.StringType, []string{"invoice.paid"})
	st, diags := createConnection(t, f.resource(t), plan, testProviderKey)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if got := modelOf[SourceConnectionResourceModel](t, st); got.ReconcileEnabled.ValueBool() {
		t.Error("reconcile_enabled = true, want false")
	}
	patch := f.bodies[2]
	if f.calls[2] != "PATCH /sources/src_1/connection" || patch["reconcileEnabled"] != false {
		t.Errorf("calls = %v, PATCH body = %v", f.calls, patch)
	}
	if _, ok := patch["credential"]; ok {
		t.Error("the recovery PATCH carries the key")
	}
}

func TestSourceConnectionCreate_AlreadyConnectedSaysImport(t *testing.T) {
	f := &fakeConnectionAPI{t: t, conn: &client.SourceConnection{ID: "conn_0", Provider: "stripe"}}
	_, diags := createConnection(t, f.resource(t), plannedConnection(), testProviderKey)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "terraform import") {
		t.Errorf("diags = %v, want an error suggesting import", diags)
	}
	if f.count("PUT /sources/src_1/connection") != 0 {
		t.Error("connected again")
	}
}

func TestSourceConnectionCreate_UnknownOutcome(t *testing.T) {
	t.Run("connected after all: recorded with a warning, sent once", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, putStatus: http.StatusServiceUnavailable, putCode: "CONNECT_OUTCOME_UNKNOWN", connectOK: true}
		st, diags := createConnection(t, f.resource(t), plannedConnection(), testProviderKey)
		if diags.HasError() || diags.WarningsCount() != 1 {
			t.Fatalf("diags = %v, want one warning", diags)
		}
		if got := modelOf[SourceConnectionResourceModel](t, st); got.ID.ValueString() != "conn_1" {
			t.Errorf("id = %v", got.ID)
		}
		if n := f.count("PUT /sources/src_1/connection"); n != 1 {
			t.Errorf("PUT sent %d times, want 1", n)
		}
	})
	t.Run("not connected: the error, sent once", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, putStatus: http.StatusServiceUnavailable, putCode: "CONNECT_OUTCOME_UNKNOWN"}
		_, diags := createConnection(t, f.resource(t), plannedConnection(), testProviderKey)
		if !diags.HasError() || f.count("PUT /sources/src_1/connection") != 1 {
			t.Errorf("diags = %v after %d PUTs, want an error after 1", diags, f.count("PUT /sources/src_1/connection"))
		}
	})
	t.Run("a refused key is not read back", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, putStatus: http.StatusUnprocessableEntity, putCode: "PROVIDER_CREDENTIAL_INVALID"}
		_, diags := createConnection(t, f.resource(t), plannedConnection(), testProviderKey)
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "credential_wo_version") {
			t.Errorf("diags = %v", diags)
		}
		if strings.Contains(diags.Errors()[0].Detail(), testProviderKey) {
			t.Error("the error shows the key")
		}
		if n := f.count("GET /sources/src_1/connection"); n != 1 {
			t.Errorf("GETs = %d, want only the pre-check", n)
		}
	})
}

func TestSourceConnectionRead(t *testing.T) {
	appliedConn := func() SourceConnectionResourceModel {
		m := plannedConnection()
		m.ID = types.StringValue("conn_1")
		m.ProviderType = types.StringValue("github")
		m.Events, _ = types.ListValueFrom(context.Background(), types.StringType, []string{"push"})
		m.ReconcileEnabled = types.BoolValue(true)
		m.Environment, m.Status, m.CredentialHint = types.StringValue("live"), types.StringValue("active"), types.StringValue("github_pat_…ab12")
		m.CredentialExpiresAt, m.AccountLabel, m.RemoteID = types.StringNull(), types.StringValue("acme/api"), types.StringValue("123")
		m.GithubRepository = types.StringValue("acme/api")
		return m
	}

	t.Run("refreshes the connection, keeps events", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: &client.SourceConnection{
			ID: "conn_1", Provider: "github", Environment: "live", Status: "credential_invalid", CredentialHint: "github_pat_…ab12",
			Events: []string{"push", "pull_request"}, ReconcileEnabled: false,
			GithubTarget: &client.GithubTarget{Kind: "repo", Owner: "acme", Repo: "api"},
		}}
		r := f.resource(t)
		resp := resource.ReadResponse{State: stateOf(t, r, ptr(appliedConn()))}
		r.Read(context.Background(), resource.ReadRequest{State: stateOf(t, r, ptr(appliedConn()))}, &resp)
		got := modelOf[SourceConnectionResourceModel](t, resp.State)
		var events []string
		got.Events.ElementsAs(context.Background(), &events, false)
		if got.Status.ValueString() != "credential_invalid" || got.ReconcileEnabled.ValueBool() ||
			got.GithubRepository.ValueString() != "acme/api" || len(events) != 1 {
			t.Errorf("state = %+v events=%v", got, events)
		}
	})

	t.Run("an import reads the GitHub target and leaves events null", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: &client.SourceConnection{
			ID: "conn_1", Provider: "github", Environment: "live", Status: "active", Events: []string{"push"},
			GithubTarget: &client.GithubTarget{Kind: "org", Org: "acme"},
		}}
		r := f.resource(t)
		imported := plannedConnection()
		imported.ID, imported.ProviderType, imported.Events = types.StringNull(), types.StringNull(), types.ListNull(types.StringType)
		imported.ReconcileEnabled = types.BoolNull()
		imported.Environment, imported.Status, imported.CredentialHint = types.StringNull(), types.StringNull(), types.StringNull()
		imported.CredentialExpiresAt, imported.AccountLabel, imported.RemoteID = types.StringNull(), types.StringNull(), types.StringNull()
		resp := resource.ReadResponse{State: stateOf(t, r, &imported)}
		r.Read(context.Background(), resource.ReadRequest{State: stateOf(t, r, &imported)}, &resp)
		got := modelOf[SourceConnectionResourceModel](t, resp.State)
		if got.GithubOrganization.ValueString() != "acme" || !got.GithubRepository.IsNull() || !got.Events.IsNull() || got.ID.ValueString() != "conn_1" {
			t.Errorf("state = %+v", got)
		}
	})

	for name, f := range map[string]*fakeConnectionAPI{
		"disconnected outside Terraform": {t: t},
		"source deleted":                 {t: t, conn: nil},
	} {
		t.Run(name+" drops it from state", func(t *testing.T) {
			f.t = t
			r := f.resource(t)
			m := appliedConn()
			if name == "source deleted" {
				m.SourceID = types.StringValue("src_gone")
			}
			resp := resource.ReadResponse{State: stateOf(t, r, &m)}
			r.Read(context.Background(), resource.ReadRequest{State: stateOf(t, r, &m)}, &resp)
			if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
				t.Errorf("diags = %v, state null = %v", resp.Diagnostics, resp.State.Raw.IsNull())
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestSourceConnectionUpdate(t *testing.T) {
	applied := func(version types.Int64) SourceConnectionResourceModel {
		m := plannedConnection()
		m.ID, m.CredentialWOVersion = types.StringValue("conn_1"), version
		m.Events, _ = types.ListValueFrom(context.Background(), types.StringType, []string{"*"})
		m.ReconcileEnabled = types.BoolValue(true)
		m.Environment, m.Status, m.CredentialHint = types.StringValue("test"), types.StringValue("active"), types.StringValue("rk_test_…This")
		m.CredentialExpiresAt, m.AccountLabel, m.RemoteID = types.StringNull(), types.StringValue("Stripe (test mode)"), types.StringValue("we_1")
		return m
	}
	update := func(t *testing.T, f *fakeConnectionAPI, plan, state SourceConnectionResourceModel, key string) (SourceConnectionResourceModel, diag.Diagnostics) {
		t.Helper()
		r := f.resource(t)
		resp := resource.UpdateResponse{State: stateOf(t, r, &state)}
		r.Update(context.Background(), resource.UpdateRequest{
			Plan: planOf(t, r, &plan), State: stateOf(t, r, &state), Config: connectionConfig(t, r, plan, key),
		}, &resp)
		if resp.Diagnostics.HasError() {
			return SourceConnectionResourceModel{}, resp.Diagnostics
		}
		return modelOf[SourceConnectionResourceModel](t, resp.State), resp.Diagnostics
	}
	connected := func() *client.SourceConnection {
		return &client.SourceConnection{ID: "conn_1", Provider: "stripe", Environment: "test", Status: "active", CredentialHint: "rk_test_…This", ReconcileEnabled: true}
	}

	t.Run("a new credential_wo_version sends the key", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: connected()}
		plan := applied(types.Int64Value(2))
		plan.CredentialHint, plan.Status = types.StringUnknown(), types.StringUnknown()
		got, diags := update(t, f, plan, applied(types.Int64Value(1)), "rk_test_replacement")
		if diags.HasError() {
			t.Fatal(diags)
		}
		if f.calls[0] != "PATCH /sources/src_1/connection" || f.bodies[0]["credential"] != "rk_test_replacement" {
			t.Errorf("calls = %v bodies = %v", f.calls, f.bodies)
		}
		if _, ok := f.bodies[0]["reconcileEnabled"]; ok {
			t.Error("reconcileEnabled sent though unchanged")
		}
		if got.CredentialHint.ValueString() != "rk_test_…new1" || !got.CredentialWO.IsNull() {
			t.Errorf("state = %+v", got)
		}
	})

	t.Run("a version set after an import adopts the stored key", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: connected()}
		_, diags := update(t, f, applied(types.Int64Value(1)), applied(types.Int64Null()), testProviderKey)
		if diags.HasError() {
			t.Fatal(diags)
		}
		if len(f.calls) != 1 || f.calls[0] != "GET /sources/src_1/connection" {
			t.Errorf("calls = %v, want only a read", f.calls)
		}
	})

	t.Run("reconcile_enabled alone", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: connected()}
		plan := applied(types.Int64Value(1))
		plan.ReconcileEnabled = types.BoolValue(false)
		got, diags := update(t, f, plan, applied(types.Int64Value(1)), testProviderKey)
		if diags.HasError() {
			t.Fatal(diags)
		}
		if _, ok := f.bodies[0]["credential"]; ok || f.bodies[0]["reconcileEnabled"] != false {
			t.Errorf("PATCH body = %v", f.bodies[0])
		}
		if got.ReconcileEnabled.ValueBool() {
			t.Error("reconcile_enabled still true")
		}
	})
}

func TestSourceConnectionDelete(t *testing.T) {
	model := plannedConnection()
	model.ID = types.StringValue("conn_1")
	model.Events = types.ListNull(types.StringType)
	model.ReconcileEnabled = types.BoolValue(true)
	model.Environment, model.Status, model.CredentialHint = types.StringValue("test"), types.StringValue("active"), types.StringValue("x")
	model.CredentialExpiresAt, model.AccountLabel, model.RemoteID = types.StringNull(), types.StringNull(), types.StringNull()

	t.Run("a webhook left at the provider is a warning", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t, conn: &client.SourceConnection{ID: "conn_1"},
			deleteBody: map[string]any{"success": true, "remoteRemoved": false, "retrying": true, "message": "Stripe was unreachable."}}
		r := f.resource(t)
		var resp resource.DeleteResponse
		r.Delete(context.Background(), resource.DeleteRequest{State: stateOf(t, r, &model)}, &resp)
		if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 ||
			!strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), "keeps trying") {
			t.Errorf("diags = %v", resp.Diagnostics)
		}
	})
	t.Run("already gone", func(t *testing.T) {
		f := &fakeConnectionAPI{t: t}
		r := f.resource(t)
		var resp resource.DeleteResponse
		r.Delete(context.Background(), resource.DeleteRequest{State: stateOf(t, r, &model)}, &resp)
		if resp.Diagnostics.HasError() {
			t.Errorf("diags = %v", resp.Diagnostics)
		}
	})
}

func TestSourceConnectionEventsReplace(t *testing.T) {
	list := func(v ...string) types.List {
		l, _ := types.ListValueFrom(context.Background(), types.StringType, v)
		return l
	}
	for name, tc := range map[string]struct {
		state, plan types.List
		want        bool
	}{
		"changed":                         {list("*"), list("invoice.paid"), true},
		"unchanged":                       {list("*"), list("*"), false},
		"recorded after an import (null)": {types.ListNull(types.StringType), list("*"), false},
		"unknown until apply":             {list("*"), types.ListUnknown(types.StringType), false},
	} {
		t.Run(name, func(t *testing.T) {
			var resp listplanmodifier.RequiresReplaceIfFuncResponse
			eventsChanged(context.Background(), planmodifier.ListRequest{StateValue: tc.state, PlanValue: tc.plan}, &resp)
			if resp.RequiresReplace != tc.want {
				t.Errorf("replace = %v, want %v", resp.RequiresReplace, tc.want)
			}
		})
	}
}
