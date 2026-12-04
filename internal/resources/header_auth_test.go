package resources

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

// The expected values come from running the API's normalizeHeaderAuthSecret
// (api/src/ingest/header-auth.ts) in Node on the same inputs.
func TestNormalizeHeaderAuthSecret(t *testing.T) {
	cases := []struct{ method, in, want string }{
		{"basic", "user:pass", "dXNlcjpwYXNz"},
		{"basic", "  Basic dXNlcjpwYXNz  ", "dXNlcjpwYXNz"},
		{"basic", "BASIC\tdXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"basic", "dXNlcjpwYXNzd29yZA", "dXNlcjpwYXNzd29yZA=="},
		{"basic", "dXNlcjpw YXNzd29yZA==", "dXNlcjpwYXNzd29yZA=="},
		{"basic", "dXNlcjpwYXNzd29yZB", "dXNlcjpwYXNzd29yZA=="},
		{"basic", "not*base64", "not*base64"},
		{"basic", "abcde", "abcde"},
		{"basic", "usér:pässwörd-1234567", "dXPDqXI6cMOkc3N3w7ZyZC0xMjM0NTY3"},
		{"basic", "Basic user:pass", "dXNlcjpwYXNz"},
		{"basic", "BasicdXNlcjpwYXNz", "BasicdXNlcjpwYXNz"},
		{"basic", "dXNlcjpwYXNz===", "dXNlcjpwYXNz==="},
		{"bearer", "Bearer tok_abcdefghijklmnop", "tok_abcdefghijklmnop"},
		{"bearer", "bearer tok_abcdefghijklmnop", "tok_abcdefghijklmnop"},
		{"bearer", "  BEARER    tok_abcdefghijklmnop ", "tok_abcdefghijklmnop"},
		{"bearer", "bearertok_abcdefghijklmnop", "bearertok_abcdefghijklmnop"},
		{"bearer", "Bearer", "Bearer"},
		{"header", "  tok_abcdefghijklmnop\n", "tok_abcdefghijklmnop"},
		{"header", "Bearer tok_abcdefghijklmnop", "Bearer tok_abcdefghijklmnop"},
	}
	for _, tc := range cases {
		if got := normalizeHeaderAuthSecret(tc.method, tc.in); got != tc.want {
			t.Errorf("normalizeHeaderAuthSecret(%q, %q) = %q, want %q", tc.method, tc.in, got, tc.want)
		}
	}
}

func TestStoredSecretMatches(t *testing.T) {
	cases := []struct {
		method, provider, configured, revealed string
		want                                   bool
	}{
		{"basic", "custom", "user:pass", "dXNlcjpwYXNz", true},
		{"basic", "custom", "user:other", "dXNlcjpwYXNz", false},
		{"bearer", "custom", "Bearer tok_abcdefghijklmnop", "tok_abcdefghijklmnop", true},
		{"header", "custom", "tok_abcdefghijklmnop", "tok_abcdefghijklmnop", true},
		// A method added to the API later: compared exactly.
		{"mtls", "custom", " tok ", "tok", false},
		// The provider's signature: trimmed, as the API stores it.
		{"signature", "stripe", "whsec_abc", "whsec_abc", true},
		{"signature", "stripe", "  whsec_abc\n", "whsec_abc", true},
		{"signature", "stripe", "Bearer whsec_abc", "whsec_abc", false},
		{"signature", "github", "user:pass", "dXNlcjpwYXNz", false},
		// chargebee and pipedrive sign with HTTP Basic: the API stores user:pass as its base64.
		{"signature", "chargebee", "user:pass", "dXNlcjpwYXNz", true},
		{"signature", "pipedrive", " Basic user:pass ", "dXNlcjpwYXNz", true},
		{"signature", "chargebee", "dXNlcjpwYXNz", "dXNlcjpwYXNz", true},
		{"signature", "chargebee", "user:other", "dXNlcjpwYXNz", false},
	}
	for _, tc := range cases {
		if got := storedSecretMatches(tc.method, tc.provider, tc.configured, tc.revealed); got != tc.want {
			t.Errorf("storedSecretMatches(%q, %q, %q, %q) = %v, want %v", tc.method, tc.provider, tc.configured, tc.revealed, got, tc.want)
		}
	}
}

func TestVerificationHeaderToState(t *testing.T) {
	api := strp("x-webhook-token")
	cases := []struct {
		name  string
		prior types.String
		api   *string
		want  types.String
	}{
		{"configured case kept", types.StringValue("X-Webhook-Token"), api, types.StringValue("X-Webhook-Token")},
		{"configured spacing kept", types.StringValue(" X-Webhook-Token "), api, types.StringValue(" X-Webhook-Token ")},
		{"another header is drift", types.StringValue("X-Other"), api, types.StringValue("x-webhook-token")},
		{"import takes the API's", types.StringNull(), api, types.StringValue("x-webhook-token")},
		{"unknown takes the API's", types.StringUnknown(), api, types.StringValue("x-webhook-token")},
		{"none is null", types.StringValue("X-Webhook-Token"), nil, types.StringNull()},
		{"empty is null", types.StringNull(), strp(""), types.StringNull()},
	}
	for _, tc := range cases {
		if got := verificationHeaderToState(tc.prior, tc.api); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVerificationMethodToState(t *testing.T) {
	if got := verificationMethodToState(nil); got.ValueString() != "signature" {
		t.Errorf("nil = %v, want signature", got)
	}
	// An open set: a method added to the API later reads back as sent.
	if got := verificationMethodToState(strp("mtls")); got.ValueString() != "mtls" {
		t.Errorf("mtls = %v, want mtls", got)
	}
}

func TestSourceVerificationSchema(t *testing.T) {
	r := &SourceResource{}
	s := schemaOf(t, r)
	method := s.Attributes["verification_method"].(schema.StringAttribute)
	if !method.Optional || !method.Computed || method.Default != nil {
		t.Errorf("verification_method: optional=%v computed=%v default=%v, want Optional+Computed with no default",
			method.Optional, method.Computed, method.Default)
	}
	check := func(v validator.String, value string) bool {
		resp := &validator.StringResponse{}
		v.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("x"), ConfigValue: types.StringValue(value)}, resp)
		return !resp.Diagnostics.HasError()
	}
	for _, ok := range []string{"signature", "bearer", "basic", "header"} {
		if !check(method.Validators[0], ok) {
			t.Errorf("verification_method %q refused", ok)
		}
	}
	if check(method.Validators[0], "Bearer") || check(method.Validators[0], "hmac") {
		t.Error("verification_method accepted a method the API refuses")
	}

	header := s.Attributes["verification_header"].(schema.StringAttribute)
	if !header.Optional || header.Computed {
		t.Errorf("verification_header: optional=%v computed=%v, want Optional only", header.Optional, header.Computed)
	}
	if check(header.Validators[0], "") || check(header.Validators[0], strings.Repeat("x", 101)) || !check(header.Validators[0], "X-Webhook-Token") {
		t.Error("verification_header length check is not 1-100")
	}
}

func TestSourceValidateConfig_VerificationHeader(t *testing.T) {
	r := &SourceResource{}
	cases := []struct {
		name           string
		method, header types.String
		wantErr        bool
	}{
		{"header with its header", types.StringValue("header"), types.StringValue("X-Webhook-Token"), false},
		{"header without one", types.StringValue("header"), types.StringNull(), true},
		{"bearer with a header", types.StringValue("bearer"), types.StringValue("X-Webhook-Token"), true},
		{"a header with no method", types.StringNull(), types.StringValue("X-Webhook-Token"), true},
		{"bearer alone", types.StringValue("bearer"), types.StringNull(), false},
		{"neither", types.StringNull(), types.StringNull(), false},
		{"unknown method", types.StringUnknown(), types.StringValue("X-Webhook-Token"), false},
		{"unknown header", types.StringValue("header"), types.StringUnknown(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newSourceModel("s", "s")
			m.VerificationMethod, m.VerificationHeader = tc.method, tc.header
			// configOf nulls every unknown value; build the config from a plan to keep these.
			cfg := tfsdk.Config{Schema: schemaOf(t, r), Raw: planOf(t, r, &m).Raw}
			resp := &resource.ValidateConfigResponse{}
			r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: cfg}, resp)
			if resp.Diagnostics.HasError() != tc.wantErr {
				t.Fatalf("errors = %v, want error %v", resp.Diagnostics, tc.wantErr)
			}
			if tc.wantErr {
				if dp, ok := resp.Diagnostics.Errors()[0].(diag.DiagnosticWithPath); !ok || !dp.Path().Equal(path.Root("verification_header")) {
					t.Errorf("error is not on verification_header: %v", resp.Diagnostics)
				}
			}
		})
	}
}

// headerAuthModel is the state of a source created with header auth on header X-Webhook-Token.
func headerAuthModel() SourceResourceModel {
	m := appliedModel()
	m.VerificationMethod = types.StringValue("header")
	m.VerificationHeader = types.StringValue("X-Webhook-Token")
	m.SigningSecret = types.StringValue("tok_abcdefghijklmnop")
	m.RejectInvalidSignatures = types.BoolValue(true)
	return m
}

// modifyPlanWithConfig runs ModifyPlan with an explicit configuration.
func modifyPlanWithConfig(t *testing.T, plan, config, state SourceResourceModel) (SourceResourceModel, diag.Diagnostics) {
	t.Helper()
	r := &SourceResource{}
	resp := resource.ModifyPlanResponse{Plan: planFrom(t, r, plan)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		Config: configOf(t, r, &config), Plan: planFrom(t, r, plan), State: stateFrom(t, r, state),
	}, &resp)
	var got SourceResourceModel
	resp.Plan.Get(context.Background(), &got)
	return got, resp.Diagnostics
}

// What the framework plans for a configuration that leaves the given Optional+Computed attributes
// out: their config is null, and UseStateForUnknown keeps the state's value in the plan.
func configWithout(m SourceResourceModel, attrs ...string) SourceResourceModel {
	for _, a := range attrs {
		switch a {
		case "signing_secret":
			m.SigningSecret = types.StringNull()
		case "verification_method":
			m.VerificationMethod = types.StringNull()
		case "reject_invalid_signatures":
			m.RejectInvalidSignatures = types.BoolNull()
		}
	}
	return m
}

func TestSourceCreate_HeaderAuth(t *testing.T) {
	src := baseSource("")
	src.VerificationMethod = strp("header")
	src.VerificationHeader = strp("x-webhook-token")
	src.HasSigningSecret = true
	src.RejectInvalidSignatures = true
	created := src
	created.SigningSecret = strp("tok_generated_by_hookbase")
	f := &fakeSourceAPI{t: t, source: src, createReply: created}
	r := newTestSourceResource(t, f)

	plan := newSourceModel("s", "s")
	plan.VerificationMethod = types.StringValue("header")
	plan.VerificationHeader = types.StringValue("X-Webhook-Token")
	plan.RejectInvalidSignatures = types.BoolUnknown()
	plan.DedupEnabled, plan.DedupStrategy, plan.DedupWindowHours = types.BoolUnknown(), types.StringUnknown(), types.Int64Unknown()

	resp := resource.CreateResponse{State: emptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: planFrom(t, r, plan)}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	if f.lastCreate["verificationMethod"] != "header" || f.lastCreate["verificationHeader"] != "X-Webhook-Token" {
		t.Errorf("create body = %v", f.lastCreate)
	}
	for _, k := range []string{"signingSecret", "rejectInvalidSignatures"} {
		if _, ok := f.lastCreate[k]; ok {
			t.Errorf("create body has %s, which was not configured: %v", k, f.lastCreate)
		}
	}
	got := readModel(t, resp.State)
	if got.VerificationMethod.ValueString() != "header" || got.VerificationHeader.ValueString() != "X-Webhook-Token" {
		t.Errorf("verification_method = %v, verification_header = %v; want header and the configured spelling",
			got.VerificationMethod, got.VerificationHeader)
	}
	if got.SigningSecret.ValueString() != "tok_generated_by_hookbase" || !got.RejectInvalidSignatures.ValueBool() {
		t.Errorf("signing_secret = %v, reject_invalid_signatures = %v", got.SigningSecret, got.RejectInvalidSignatures)
	}
}

func TestSourceCreate_SignatureByDefault(t *testing.T) {
	src := baseSource("github")
	src.VerificationMethod = strp("signature")
	created := src
	created.SigningSecret = strp("generated")
	f := &fakeSourceAPI{t: t, source: src, createReply: created}
	r := newTestSourceResource(t, f)

	plan := newSourceModel("s", "s")
	plan.ProviderType = types.StringValue("github")
	resp := resource.CreateResponse{State: emptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: planFrom(t, r, plan)}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	for _, k := range []string{"verificationMethod", "verificationHeader"} {
		if _, ok := f.lastCreate[k]; ok {
			t.Errorf("create body has %s, which was not configured: %v", k, f.lastCreate)
		}
	}
	got := readModel(t, resp.State)
	if got.VerificationMethod.ValueString() != "signature" || !got.VerificationHeader.IsNull() {
		t.Errorf("verification_method = %v, verification_header = %v", got.VerificationMethod, got.VerificationHeader)
	}
}

// The API stores a basic credential as the base64 pair and a bearer token without a pasted
// "Bearer " prefix. A refresh keeps the configured form while it is what the API stored, so the
// next plan shows no diff; a credential rotated outside Terraform reads back as the API's.
func TestSourceRead_HeaderAuthCredentialKeepsConfiguredForm(t *testing.T) {
	cases := []struct {
		method, configured, revealed, want string
	}{
		{"basic", "ci-user:s3cret-passw0rd-x", "Y2ktdXNlcjpzM2NyZXQtcGFzc3cwcmQteA==", "ci-user:s3cret-passw0rd-x"},
		{"bearer", "Bearer tok_abcdefghijklmnop", "tok_abcdefghijklmnop", "Bearer tok_abcdefghijklmnop"},
		{"header", "tok_abcdefghijklmnop", "tok_rotated_elsewhere", "tok_rotated_elsewhere"},
		{"basic", "ci-user:s3cret-passw0rd-x", "aG9va2Jhc2U6cm90YXRlZA==", "aG9va2Jhc2U6cm90YXRlZA=="},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.want, func(t *testing.T) {
			src := baseSource("")
			src.VerificationMethod = strp(tc.method)
			src.HasSigningSecret = true
			f := &fakeSourceAPI{t: t, source: src, secret: tc.revealed}
			r := newTestSourceResource(t, f)

			state := appliedModel()
			state.ProviderType = types.StringNull()
			state.VerificationMethod = types.StringValue(tc.method)
			state.SigningSecret = types.StringValue(tc.configured)
			resp := resource.ReadResponse{State: emptyState(t, r)}
			r.Read(context.Background(), resource.ReadRequest{State: stateFrom(t, r, state)}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Read: %v", resp.Diagnostics)
			}
			if got := readModel(t, resp.State); got.SigningSecret.ValueString() != tc.want {
				t.Errorf("signing_secret = %q, want %q", got.SigningSecret.ValueString(), tc.want)
			}
		})
	}
}

func TestSourceRead_VerificationFields(t *testing.T) {
	src := baseSource("")
	src.VerificationMethod = strp("header")
	src.VerificationHeader = strp("x-webhook-token")
	f := &fakeSourceAPI{t: t, source: src}
	r := newTestSourceResource(t, f)

	state := appliedModel()
	state.ProviderType = types.StringNull()
	state.SigningSecret = types.StringNull()
	state.VerificationMethod = types.StringValue("header")
	state.VerificationHeader = types.StringValue("X-Webhook-Token")
	read := func(st SourceResourceModel) SourceResourceModel {
		t.Helper()
		resp := resource.ReadResponse{State: emptyState(t, r)}
		r.Read(context.Background(), resource.ReadRequest{State: stateFrom(t, r, st)}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Read: %v", resp.Diagnostics)
		}
		return readModel(t, resp.State)
	}
	if got := read(state); got.VerificationHeader.ValueString() != "X-Webhook-Token" {
		t.Errorf("verification_header = %v, want the configured spelling kept", got.VerificationHeader)
	}

	// Changed outside Terraform: a method this provider version doesn't know reads back as sent.
	f.source.VerificationMethod = strp("mtls")
	f.source.VerificationHeader = nil
	got := read(state)
	if got.VerificationMethod.ValueString() != "mtls" || !got.VerificationHeader.IsNull() {
		t.Errorf("verification_method = %v, verification_header = %v", got.VerificationMethod, got.VerificationHeader)
	}

	// An API from before header auth sends neither: signature.
	f.source.VerificationMethod = nil
	if got := read(state); got.VerificationMethod.ValueString() != "signature" {
		t.Errorf("verification_method = %v, want signature", got.VerificationMethod)
	}
}

func TestSourceModifyPlan_VerificationMethodChange(t *testing.T) {
	t.Run("signature to bearer with the credential configured", func(t *testing.T) {
		state := appliedModel()
		plan := state
		plan.VerificationMethod = types.StringValue("bearer")
		plan.SigningSecret = types.StringValue("tok_abcdefghijklmnop")
		got, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "reject_invalid_signatures"), state)
		if diags.HasError() {
			t.Fatalf("ModifyPlan: %v", diags)
		}
		if got.SigningSecret.ValueString() != "tok_abcdefghijklmnop" {
			t.Errorf("signing_secret = %v, want the configured credential", got.SigningSecret)
		}
		if !got.RejectInvalidSignatures.IsUnknown() || !got.HasSigningSecret.IsUnknown() || !got.AwaitingSigningSecret.IsUnknown() {
			t.Errorf("reject=%v has_secret=%v awaiting=%v, want unknown: the API sets them",
				got.RejectInvalidSignatures, got.HasSigningSecret, got.AwaitingSigningSecret)
		}
		body := marshalUpdate(t, got, state)
		if body["verificationMethod"] != "bearer" || body["signingSecret"] != "tok_abcdefghijklmnop" {
			t.Errorf("update body = %v", body)
		}
		for _, k := range []string{"rejectInvalidSignatures", "verificationHeader"} {
			if _, ok := body[k]; ok {
				t.Errorf("update body has %s: %v", k, body)
			}
		}
	})

	t.Run("a configured reject_invalid_signatures stands", func(t *testing.T) {
		state := appliedModel()
		plan := state
		plan.VerificationMethod = types.StringValue("bearer")
		plan.SigningSecret = types.StringValue("tok_abcdefghijklmnop")
		got, _ := modifyPlanWithConfig(t, plan, plan, state)
		if got.RejectInvalidSignatures.IsUnknown() || got.RejectInvalidSignatures.ValueBool() {
			t.Errorf("reject_invalid_signatures = %v, want the configured false", got.RejectInvalidSignatures)
		}
	})

	t.Run("the same configured secret is re-sent with the switch", func(t *testing.T) {
		state := headerAuthModel()
		plan := state
		plan.VerificationMethod = types.StringValue("bearer")
		plan.VerificationHeader = types.StringNull()
		got, diags := modifyPlanWithConfig(t, plan, plan, state)
		if diags.HasError() {
			t.Fatalf("ModifyPlan: %v", diags)
		}
		body := marshalUpdate(t, got, state)
		if body["signingSecret"] != "tok_abcdefghijklmnop" || body["verificationMethod"] != "bearer" {
			t.Errorf("update body = %v", body)
		}
		if v, ok := body["verificationHeader"]; !ok || v != nil {
			t.Errorf("verificationHeader = %v (present %v), want null for the removed header", v, ok)
		}
		// Moving between header methods leaves rejection to the source's setting.
		if got.RejectInvalidSignatures.IsUnknown() {
			t.Error("reject_invalid_signatures unknown on a header to bearer switch")
		}
	})

	t.Run("an unset credential is left to the API", func(t *testing.T) {
		state := headerAuthModel()
		plan := state
		plan.VerificationMethod = types.StringValue("bearer")
		plan.VerificationHeader = types.StringNull()
		got, _ := modifyPlanWithConfig(t, plan, configWithout(plan, "signing_secret"), state)
		if !got.SigningSecret.IsUnknown() {
			t.Fatalf("signing_secret = %v, want unknown", got.SigningSecret)
		}
		if _, ok := marshalUpdate(t, got, state)["signingSecret"]; ok {
			t.Error("update body has signingSecret, which is not configured")
		}
	})

	t.Run("unchanged method sends neither field", func(t *testing.T) {
		state := headerAuthModel()
		plan := state
		plan.Name = types.StringValue("renamed")
		got, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "verification_method", "signing_secret"), state)
		if diags.HasError() {
			t.Fatalf("ModifyPlan: %v", diags)
		}
		if got.SigningSecret.IsUnknown() || got.HasSigningSecret.IsUnknown() {
			t.Error("a rename marked the credential unknown")
		}
		body := marshalUpdate(t, got, state)
		for _, k := range []string{"verificationMethod", "verificationHeader", "signingSecret"} {
			if _, ok := body[k]; ok {
				t.Errorf("update body has %s: %v", k, body)
			}
		}
	})

	t.Run("a changed header is sent as configured", func(t *testing.T) {
		state := headerAuthModel()
		plan := state
		plan.VerificationHeader = types.StringValue("X-Other-Token")
		if v := marshalUpdate(t, plan, state)["verificationHeader"]; v != "X-Other-Token" {
			t.Errorf("verificationHeader = %v, want X-Other-Token", v)
		}
	})

	t.Run("provider change on a header-auth source keeps the credential", func(t *testing.T) {
		state := headerAuthModel()
		state.ProviderType = types.StringNull()
		plan := state
		plan.ProviderType = types.StringValue("github")
		got, _ := modifyPlanWithConfig(t, plan, configWithout(plan, "signing_secret"), state)
		if got.SigningSecret.ValueString() != "tok_abcdefghijklmnop" {
			t.Errorf("signing_secret = %v, want it kept", got.SigningSecret)
		}
		if _, ok := marshalUpdate(t, got, state)["signingSecret"]; ok {
			t.Error("update body re-sent an unconfigured credential")
		}
	})

	t.Run("header kept from state still needs its header", func(t *testing.T) {
		state := headerAuthModel()
		plan := state
		plan.VerificationHeader = types.StringNull()
		_, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "verification_method"), state)
		if diags.ErrorsCount() != 1 {
			t.Fatalf("errors = %v, want one", diags)
		}
		if dp, ok := diags.Errors()[0].(diag.DiagnosticWithPath); !ok || !dp.Path().Equal(path.Root("verification_header")) {
			t.Errorf("error is not on verification_header: %v", diags)
		}
	})
}

func TestSourceModifyPlan_ConnectedVerification(t *testing.T) {
	state := connectedModel(t)
	cases := []struct {
		attribute string
		mutate    func(*SourceResourceModel)
	}{
		{"verification_method", func(m *SourceResourceModel) { m.VerificationMethod = types.StringValue("bearer") }},
		{"verification_header", func(m *SourceResourceModel) {
			m.VerificationMethod = types.StringValue("header")
			m.VerificationHeader = types.StringValue("X-Webhook-Token")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.attribute, func(t *testing.T) {
			plan := state
			tc.mutate(&plan)
			_, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "signing_secret"), state)
			found := false
			for _, d := range diags.Errors() {
				if dp, ok := d.(diag.DiagnosticWithPath); ok && dp.Path().Equal(path.Root(tc.attribute)) &&
					strings.Contains(d.Detail(), "connected to Stripe") {
					found = true
				}
			}
			if !found {
				t.Errorf("no connected-source error on %s: %v", tc.attribute, diags)
			}
		})
	}

	plan := state
	plan.VerificationMethod = types.StringValue("signature")
	if _, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "signing_secret"), state); diags.HasError() {
		t.Errorf("configuring the current method failed: %v", diags)
	}
}

func TestSourceUpdate_HeaderAuthSwitch(t *testing.T) {
	ctx := context.Background()

	t.Run("bearer to header with the token kept reads it back", func(t *testing.T) {
		src := baseSource("")
		src.VerificationMethod = strp("header")
		src.VerificationHeader = strp("x-webhook-token")
		src.HasSigningSecret = true
		src.RejectInvalidSignatures = true
		f := &fakeSourceAPI{t: t, source: src, secret: "tok_abcdefghijklmnop"}
		r := newTestSourceResource(t, f)

		state := headerAuthModel()
		state.ProviderType = types.StringNull()
		state.VerificationMethod = types.StringValue("bearer")
		state.VerificationHeader = types.StringNull()
		plan := state
		plan.VerificationMethod = types.StringValue("header")
		plan.VerificationHeader = types.StringValue("X-Webhook-Token")
		plan, diags := modifyPlanWithConfig(t, plan, configWithout(plan, "signing_secret"), state)
		if diags.HasError() {
			t.Fatalf("ModifyPlan: %v", diags)
		}

		resp := resource.UpdateResponse{State: emptyState(t, r)}
		r.Update(ctx, resource.UpdateRequest{Plan: planFrom(t, r, plan), State: stateFrom(t, r, state)}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update: %v", resp.Diagnostics)
		}
		if f.lastPatch["verificationMethod"] != "header" || f.lastPatch["verificationHeader"] != "X-Webhook-Token" {
			t.Errorf("PATCH = %v", f.lastPatch)
		}
		if _, ok := f.lastPatch["signingSecret"]; ok {
			t.Error("PATCH carried an unconfigured signingSecret")
		}
		got := readModel(t, resp.State)
		if got.SigningSecret.ValueString() != "tok_abcdefghijklmnop" || got.VerificationHeader.ValueString() != "X-Webhook-Token" {
			t.Errorf("signing_secret = %v, verification_header = %v", got.SigningSecret, got.VerificationHeader)
		}
	})

	t.Run("an unrefreshed state from before header auth keeps its planned null", func(t *testing.T) {
		src := baseSource("github")
		src.VerificationMethod = strp("signature")
		src.HasSigningSecret = true
		f := &fakeSourceAPI{t: t, source: src, revealStatus: http.StatusForbidden}
		r := newTestSourceResource(t, f)

		old := appliedModel()
		old.VerificationMethod = types.StringNull()
		plan := old
		plan.Name = types.StringValue("renamed")
		resp := resource.UpdateResponse{State: emptyState(t, r)}
		r.Update(ctx, resource.UpdateRequest{Plan: planFrom(t, r, plan), State: stateFrom(t, r, old)}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update: %v", resp.Diagnostics)
		}
		if got := readModel(t, resp.State); !got.VerificationMethod.IsNull() {
			t.Errorf("verification_method = %v, want the planned null", got.VerificationMethod)
		}
		for _, k := range []string{"verificationMethod", "verificationHeader"} {
			if _, ok := f.lastPatch[k]; ok {
				t.Errorf("PATCH has %s: %v", k, f.lastPatch)
			}
		}
	})
}

// The data source reads both fields, the header as the API stores it.
func TestSourceDataSource_VerificationFields(t *testing.T) {
	src := baseSource("")
	src.VerificationMethod = strp("header")
	src.VerificationHeader = strp("x-webhook-token")
	f := &fakeSourceAPI{t: t, source: src}
	srv := f.server()
	t.Cleanup(srv.Close)
	d := &SourceDataSource{client: &client.Client{BaseURL: srv.URL, OrganizationID: "org-1", APIKey: "key", HTTPClient: srv.Client()}}
	got := readDataSource[SourceDataSourceModel](t, d, map[string]string{"id": "src_1"})
	if got.VerificationMethod.ValueString() != "header" || got.VerificationHeader.ValueString() != "x-webhook-token" {
		t.Errorf("verification_method = %v, verification_header = %v", got.VerificationMethod, got.VerificationHeader)
	}
}
