package resources

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

// metaVerifyTokenProviders are the providers whose sources carry a Meta "Verify token"
// (META_PROVIDERS in api/src/utils/verifyToken.ts). Only these are asked for one on read: the
// API answers GET sources/:id/verify-token with a 400 for every other provider.
var metaVerifyTokenProviders = map[string]bool{
	"whatsapp": true,
}

// connectedDedupWindowHours is the shortest duplicate window a connected source may have
// (CONNECTED_DEDUP_WINDOW_HOURS in api/src/services/connections): connecting sets 168.
const connectedDedupWindowHours = 168

// sourceConnectionAttrTypes is the shape of the computed connection attribute.
var sourceConnectionAttrTypes = map[string]attr.Type{
	"provider":          types.StringType,
	"status":            types.StringType,
	"environment":       types.StringType,
	"reconcile_enabled": types.BoolType,
}

var connectionProviderNames = map[string]string{
	"stripe": "Stripe",
	"github": "GitHub",
	"paddle": "Paddle",
}

var (
	_ resource.Resource                   = &SourceResource{}
	_ resource.ResourceWithImportState    = &SourceResource{}
	_ resource.ResourceWithModifyPlan     = &SourceResource{}
	_ resource.ResourceWithValidateConfig = &SourceResource{}
)

type SourceResource struct {
	client *client.Client
}

type SourceResourceModel struct {
	ID                      types.String `tfsdk:"id"`
	Name                    types.String `tfsdk:"name"`
	Slug                    types.String `tfsdk:"slug"`
	ProviderType            types.String `tfsdk:"provider_type"`
	CatalogProvider         types.String `tfsdk:"catalog_provider"`
	Description             types.String `tfsdk:"description"`
	SigningSecret           types.String `tfsdk:"signing_secret"`
	VerifyToken             types.String `tfsdk:"verify_token"`
	VerificationMethod      types.String `tfsdk:"verification_method"`
	VerificationHeader      types.String `tfsdk:"verification_header"`
	HasSigningSecret        types.Bool   `tfsdk:"has_signing_secret"`
	VerifiesWithoutSecret   types.Bool   `tfsdk:"verifies_without_secret"`
	AwaitingSigningSecret   types.Bool   `tfsdk:"awaiting_signing_secret"`
	RejectInvalidSignatures types.Bool   `tfsdk:"reject_invalid_signatures"`
	RateLimitPerMinute      types.Int64  `tfsdk:"rate_limit_per_minute"`
	IsActive                types.Bool   `tfsdk:"is_active"`
	IPFilterMode            types.String `tfsdk:"ip_filter_mode"`
	IPAllowlist             types.List   `tfsdk:"ip_allowlist"`
	IPDenylist              types.List   `tfsdk:"ip_denylist"`
	EncryptFields           types.List   `tfsdk:"encrypt_fields"`
	MaskFields              types.List   `tfsdk:"mask_fields"`
	DedupEnabled            types.Bool   `tfsdk:"dedup_enabled"`
	DedupStrategy           types.String `tfsdk:"dedup_strategy"`
	DedupWindowHours        types.Int64  `tfsdk:"dedup_window_hours"`
	DedupCustomHeader       types.String `tfsdk:"dedup_custom_header"`
	TransientMode           types.Bool   `tfsdk:"transient_mode"`
	AllowedMethods          types.List   `tfsdk:"allowed_methods"`
	IngestURL               types.String `tfsdk:"ingest_url"`
	Connection              types.Object `tfsdk:"provider_connection"`
	CreatedAt               types.String `tfsdk:"created_at"`
	UpdatedAt               types.String `tfsdk:"updated_at"`
}

func NewSourceResource() resource.Resource {
	return &SourceResource{}
}

func (r *SourceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_source"
}

func (r *SourceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Hookbase inbound webhook source.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Source ID.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Source name (1-100 characters).",
				Required:    true,
			},
			"slug": schema.StringAttribute{
				Description: "URL-safe identifier. Lowercase alphanumeric and hyphens only. Changing this forces a new resource.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"provider_type": schema.StringAttribute{
				Description: "Webhook provider, which selects the signature scheme used to verify incoming requests. " +
					"The value is the integration's provider id, as shown for each integration at " +
					"https://www.hookbase.app/integrations (for example github, stripe or standard-webhooks). " +
					"Omit for a source that accepts unsigned requests. The API validates the value, so an " +
					"unsupported provider fails at apply with the API's error. Changing it updates the source " +
					"in place; switching to a provider whose secret the vendor issues needs signing_secret set " +
					"in the same change.",
				Optional: true,
			},
			"catalog_provider": schema.StringAttribute{
				Description: "The provider-catalog entry the source is made from, by its id in " +
					"GET /api/catalog/providers (for example stripe, github or salesforce). It records that the " +
					"sender is that vendor, whose IP addresses every customer shares, so a bridge destination " +
					"does not count the source's IP allowlist as proof of the sender. The API rejects an id " +
					"that is not in the catalog. Set at create only: changing it forces a new resource (and " +
					"so a new signing secret), and removing it from configuration keeps the recorded value. " +
					"Null when the source was not made from a catalog entry.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 100),
				},
				PlanModifiers: []planmodifier.String{
					// First, so an unset value plans as the recorded one rather than unknown, which
					// RequiresReplace would read as a change.
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"description": schema.StringAttribute{
				Description: "Source description.",
				Optional:    true,
			},
			"verification_method": schema.StringAttribute{
				Description: "How ingest checks a request: signature (the default) checks the provider's " +
					"signature with signing_secret; bearer, basic and header instead check a static credential, " +
					"which is signing_secret, for a sender that can't sign: bearer expects " +
					"\"Authorization: Bearer <signing_secret>\", basic \"Authorization: Basic <signing_secret>\" " +
					"(the base64 of username:password), and header the token in the header named by " +
					"verification_header. The provider still decides event types and duplicate ids. Leave " +
					"signing_secret unset at create and Hookbase generates the credential, or set it (16-1024 " +
					"visible ASCII characters, at least 8 of them different; for basic, the password). " +
					"Switching an existing source to bearer, basic or header needs signing_secret set in the " +
					"same change (except between bearer and header, which keep the token), and switching back " +
					"to signature needs the provider's secret, unless the provider takes none. Moving a source " +
					"from signature to a header method turns reject_invalid_signatures on unless it is " +
					"configured. wise, wise-sandbox and aws-sns can't use header auth, and a source connected " +
					"to its provider can't change its method. When not set, the source keeps its current " +
					"method (signature for a new source).",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.OneOf(verificationMethods...),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"verification_header": schema.StringAttribute{
				Description: "The header a verification_method = \"header\" source reads its token from, for " +
					"example X-Webhook-Token, and required with that method; not allowed with any other. The " +
					"API refuses headers Hookbase stores with each event or that HTTP or Cloudflare set (such " +
					"as content-type, user-agent, idempotency-key, or anything starting cf-, x-forwarded-, " +
					"x-hookbase- or content-). Header names are not case-sensitive: the API stores the name " +
					"lowercase, which shows no diff against the configured name. After an import there is no " +
					"configured value to compare with, so a name written in another case shows a one-time " +
					"update in the next plan, which changes nothing; write it lowercase to avoid it.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, maxVerificationHeaderLength),
				},
			},
			"signing_secret": schema.StringAttribute{
				Description: "Webhook signing secret, or for public-key providers the vendor's public key. " +
					"Whether to set it depends on the provider (see each integration at " +
					"https://www.hookbase.app/integrations): " +
					"for providers where Hookbase issues the secret (e.g. github, gitlab, bitbucket, typeform, " +
					"or no provider) leave it unset and Hookbase generates one, which is stored in state at " +
					"create so you can paste it into the vendor; " +
					"for providers where the vendor issues the secret or public key (e.g. stripe, shopify, " +
					"slack, standard-webhooks/svix, airtable, gitlab-signing-token, discord, sendgrid) copy it " +
					"from the vendor — public keys and format-checked keys (standard-webhooks/svix, airtable, " +
					"gitlab-signing-token) are rejected without it, and the rest are created with no secret " +
					"(awaiting_signing_secret is true, events unverified) until it is set; " +
					"asana and notion issue it only after the ingest URL is registered, so leave it unset at " +
					"create (awaiting_signing_secret is true) and set it once received; " +
					"wise, wise-sandbox and aws-sns verify against keys the vendor publishes, so it must be " +
					"omitted (verifies_without_secret is true); " +
					"chargebee and pipedrive sign with HTTP Basic, so set username:password, which the API " +
					"stores as its base64 and which shows no diff against the configured value. " +
					"For a source with verification_method bearer, basic or header it is the credential the " +
					"sender sends instead; see verification_method. The API stores a bearer token without a " +
					"pasted \"Bearer \" prefix and a basic username:password as its base64, which shows no " +
					"diff against the configured value. " +
					"Null in state when the source has no secret. Removing it from configuration leaves the " +
					"stored secret unchanged.",
				Optional:  true,
				Computed:  true,
				Sensitive: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"verify_token": schema.StringAttribute{
				Description: "Meta \"Verify token\" for WhatsApp sources (provider_type = \"whatsapp\" only; the API " +
					"rejects it for any other provider). Copy it into Meta's webhook \"Verify token\" field. " +
					"Generated by Hookbase if not set (8-256 visible ASCII characters when set). Null for " +
					"providers without one.",
				Optional:  true,
				Computed:  true,
				Sensitive: true,
				Validators: []validator.String{
					// Mirrors the API's format check. An empty string in particular would make the API
					// generate a fresh token, which can never match the planned "".
					stringvalidator.LengthBetween(8, 256),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"has_signing_secret": schema.BoolAttribute{
				Description: "Whether a signing secret is stored for this source.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"verifies_without_secret": schema.BoolAttribute{
				Description: "True when the provider signs with a key it publishes (wise, wise-sandbox, aws-sns), " +
					"so no signing secret is stored or needed.",
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"awaiting_signing_secret": schema.BoolAttribute{
				Description: "True when no secret is set and only the vendor can issue one (e.g. stripe or " +
					"shopify created without signing_secret, or asana/notion, which issue it only after the " +
					"ingest URL is registered); events are accepted unverified until it is set.",
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"reject_invalid_signatures": schema.BoolAttribute{
				Description: "Reject webhooks with invalid signatures. When not configured, the API's value is " +
					"kept: false for a new source, true once the source is connected to its provider " +
					"(see provider_connection). Removing it from configuration keeps the current value.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"rate_limit_per_minute": schema.Int64Attribute{
				Description: "Rate limit per minute (1-100000). Requires paid plan.",
				Optional:    true,
			},
			"is_active": schema.BoolAttribute{
				Description: "Whether the source is active.",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
			},
			"ip_filter_mode": schema.StringAttribute{
				Description: "IP filtering mode: none, allowlist, denylist, or both.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("none"),
			},
			"ip_allowlist": schema.ListAttribute{
				Description: "IP addresses or CIDR ranges to allow.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"ip_denylist": schema.ListAttribute{
				Description: "IP addresses or CIDR ranges to deny.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"encrypt_fields": schema.ListAttribute{
				Description: "Field names to encrypt.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"mask_fields": schema.ListAttribute{
				Description: "Field names to mask in the UI.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"dedup_enabled": schema.BoolAttribute{
				Description: "Enable event deduplication. When not configured, the API's value is kept: false for " +
					"a new source, true once the source is connected to its provider. Removing it from " +
					"configuration keeps the current value.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"dedup_strategy": schema.StringAttribute{
				Description: "Deduplication strategy: auto, provider_id, payload_hash, idempotency_key, or none. " +
					"When not configured, the API's value is kept (auto for a new source). A connected source " +
					"must use auto.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"dedup_window_hours": schema.Int64Attribute{
				Description: "Deduplication window in hours (1-168). When not configured, the API's value is kept: " +
					"24 for a new source, 168 once the source is connected to its provider, which is the " +
					"only value a connected source accepts.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"dedup_custom_header": schema.StringAttribute{
				Description: "Custom header name for idempotency key dedup strategy. A connected source can't have one.",
				Optional:    true,
			},
			"transient_mode": schema.BoolAttribute{
				Description: "Discard payloads after routing (HIPAA/GDPR compliance).",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
			},
			"allowed_methods": schema.ListAttribute{
				Description: "HTTP methods the ingest endpoint accepts: GET, POST, PUT, PATCH, DELETE, HEAD. " +
					"Omit or set to an empty list to accept any method.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"ingest_url": schema.StringAttribute{
				Description: "The public URL for sending webhooks to this source.",
				Computed:    true,
			},
			"provider_connection": schema.SingleNestedAttribute{
				Description: "The source's connection to its provider (Stripe, GitHub or Paddle), made in the " +
					"dashboard or with the API, or null when it isn't connected. While connected, the " +
					"provider issues the signing secret and the source keeps signature rejection on and " +
					"duplicate detection on (strategy auto, 168-hour window, no custom header). Planning a " +
					"change to any of those, or to provider_type, is an error: remove the attribute from " +
					"configuration (or match the connected value), or disconnect the source first.",
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"provider": schema.StringAttribute{
						Description: "stripe, github or paddle.",
						Computed:    true,
					},
					"status": schema.StringAttribute{
						Description: "pending, active, error or credential_invalid.",
						Computed:    true,
					},
					"environment": schema.StringAttribute{
						Description: "live, test (Stripe) or sandbox (Paddle), from the provider key.",
						Computed:    true,
					},
					"reconcile_enabled": schema.BoolAttribute{
						Description: "Whether recovery of missed events is on.",
						Computed:    true,
					},
				},
			},
			"created_at": schema.StringAttribute{
				Description: "Creation timestamp.",
				Computed:    true,
			},
			"updated_at": schema.StringAttribute{
				Description: "Last update timestamp.",
				Computed:    true,
			},
		},
	}
}

func (r *SourceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected Resource Configure Type", "Expected *client.Client")
		return
	}
	r.client = c
}

func (r *SourceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan SourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createReq, diags := buildCreateSourceRequest(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	created, err := r.client.CreateSource(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError("Error creating source", err.Error())
		return
	}

	// Re-read to get full object with timestamps
	source, err := r.client.GetSource(ctx, created.ID)
	if err != nil {
		resp.Diagnostics.AddError("Error reading source after create", err.Error())
		return
	}

	mapSourceToState(ctx, source, &plan, &resp.Diagnostics)
	applyCreatedCredentials(created, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *SourceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state SourceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	source, err := r.client.GetSource(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		// Deleted outside Terraform: dropped from state, so the next plan creates it again.
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error reading source", err.Error())
		return
	}

	mapSourceToState(ctx, source, &state, &resp.Diagnostics)
	state.SigningSecret = r.readSigningSecret(ctx, source, state.SigningSecret)
	state.VerifyToken = r.readVerifyToken(ctx, source, state.VerifyToken)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *SourceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state SourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	updateReq, diags := buildUpdateSourceRequest(ctx, plan, state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// PATCH answers {success:true} only, so the reply carries nothing to map.
	if _, err := r.client.UpdateSource(ctx, plan.ID.ValueString(), updateReq); err != nil {
		resp.Diagnostics.AddError("Error updating source", err.Error())
		return
	}

	// Re-read to get full object with timestamps
	source, err := r.client.GetSource(ctx, plan.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading source after update", err.Error())
		return
	}

	plannedSecret, plannedToken, plannedCatalog := plan.SigningSecret, plan.VerifyToken, plan.CatalogProvider
	plannedMethod := plan.VerificationMethod
	mapSourceToState(ctx, source, &plan, &resp.Diagnostics)
	// An update never changes catalog_provider, so a known planned value (the prior state's) stands.
	// It is null when the state predates the attribute and was not refreshed (-refresh=false after
	// upgrading); the next refresh fills it in. The same goes for verification_method, which is the
	// configured one when it was sent.
	if !plannedCatalog.IsUnknown() {
		plan.CatalogProvider = plannedCatalog
	}
	if !plannedMethod.IsUnknown() {
		plan.VerificationMethod = plannedMethod
	}

	// A credential that was sent is stored as sent. One that wasn't keeps its planned value when
	// that is known (it equals the prior state), and is read back from the API only when the plan
	// left it unknown — a provider change, after which the API may have cleared the secret
	// (built-in and secret-after-registration providers) or generated a verify token (WhatsApp).
	switch {
	case updateReq.SigningSecret != nil:
		plan.SigningSecret = types.StringValue(*updateReq.SigningSecret)
	case plannedSecret.IsUnknown():
		plan.SigningSecret = r.readSigningSecret(ctx, source, types.StringNull())
	default:
		plan.SigningSecret = plannedSecret
	}
	switch {
	case updateReq.VerifyToken != nil:
		plan.VerifyToken = types.StringValue(*updateReq.VerifyToken)
	case plannedToken.IsUnknown():
		plan.VerifyToken = r.readVerifyToken(ctx, source, types.StringNull())
	default:
		plan.VerifyToken = plannedToken
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// ValidateConfig checks at plan time what the API would refuse about verification_header at apply:
// verification_method = "header" needs it, and no other method takes one.
func (r *SourceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var method, header types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("verification_method"), &method)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("verification_header"), &header)...)
	if resp.Diagnostics.HasError() || method.IsUnknown() || header.IsUnknown() {
		return
	}
	switch {
	case !method.IsNull() && method.ValueString() == "header" && header.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("verification_header"), "Missing verification_header",
			"verification_method \"header\" needs verification_header: the header the sender puts the token "+
				"in, for example X-Webhook-Token.")
	case !header.IsNull() && (method.IsNull() || method.ValueString() != "header"):
		resp.Diagnostics.AddAttributeError(path.Root("verification_header"), "Unexpected verification_header",
			"verification_header only applies to a source with verification_method = \"header\". Set "+
				"verification_method = \"header\", or remove verification_header.")
	}
}

// ModifyPlan marks the values a provider_type change can alter server-side as unknown, so the
// plan doesn't promise the prior state for them: the API clears the secret when switching to a
// provider that takes none (or issues it after registration), generates a verify token when
// switching to WhatsApp, and derives the three status flags from provider and secret. A
// verification_method change does the same to the secret and the flags (the API keeps a bearer or
// header token when moving between those two, and clears the secret when moving back to the
// signature of a provider that takes none), and moving from the signature to a header method turns
// signature rejection on unless the update sets it. On a connected source it also fails the plan
// for a change the connection doesn't allow (checkConnectedSettings).
func (r *SourceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Create or destroy: nothing in state to carry over.
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state SourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var configSecret, configToken types.String
	var configReject types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("signing_secret"), &configSecret)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("verify_token"), &configToken)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("reject_invalid_signatures"), &configReject)...)
	if resp.Diagnostics.HasError() {
		return
	}

	providerChanged := !plan.ProviderType.Equal(state.ProviderType)
	methodChanged := verificationMethodChanged(plan, state)
	planHeaderAuth := !plan.VerificationMethod.IsUnknown() && isHeaderAuthMethod(verificationMethodOf(plan.VerificationMethod))
	if credentialRechecked(plan, state) && configSecret.IsNull() {
		plan.SigningSecret = types.StringUnknown()
	}
	if providerChanged && configToken.IsNull() {
		plan.VerifyToken = types.StringUnknown()
	}
	if providerChanged || methodChanged || !plan.SigningSecret.Equal(state.SigningSecret) {
		plan.HasSigningSecret = types.BoolUnknown()
		plan.VerifiesWithoutSecret = types.BoolUnknown()
		plan.AwaitingSigningSecret = types.BoolUnknown()
	}
	// From the signature into header auth, the API turns rejection on unless the update sets it, so
	// an unconfigured value is left out of the update and read back.
	if methodChanged && planHeaderAuth && !isHeaderAuthMethod(verificationMethodOf(state.VerificationMethod)) && configReject.IsNull() {
		plan.RejectInvalidSignatures = types.BoolUnknown()
	}
	// A "header" source kept from state (verification_method unset) still needs its header.
	if !plan.VerificationMethod.IsUnknown() && verificationMethodOf(plan.VerificationMethod) == "header" &&
		plan.VerificationHeader.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("verification_header"), "Missing verification_header",
			"This source uses verification_method \"header\", which needs verification_header: the header the "+
				"sender puts the token in. Set verification_header, or set verification_method to another method.")
	}

	checkConnectedSettings(plan, state, configSecret, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// checkConnectedSettings fails the plan when the refreshed source is connected to its provider and
// the plan would change a setting the connection holds fixed. The API refuses that PATCH with 409
// SOURCE_CONNECTED (connectedSettingChanges in api/src/routes/sources.ts, whose rules this
// mirrors), so the error comes at plan time instead, naming the attribute and the fix.
//
// The four attributes with no default follow the API when unset, so a configuration that leaves
// them out never conflicts. A configured signing_secret does once the provider has issued a new
// one, and so does an unset provider_type on a source the connection gave a provider.
func checkConnectedSettings(plan, state SourceResourceModel, configSecret types.String, diags *diag.Diagnostics) {
	if state.Connection.IsNull() || state.Connection.IsUnknown() {
		return
	}
	connProvider := ""
	if v, ok := state.Connection.Attributes()["provider"].(types.String); ok {
		connProvider = v.ValueString()
	}
	name := connectionProviderNames[connProvider]
	if name == "" {
		name = "its provider"
	}
	conflict := func(attribute, held, fix string) {
		diags.AddAttributeError(path.Root(attribute), "Setting held by the source's connection",
			fmt.Sprintf("This source is connected to %s, which holds %s fixed while the source is connected. %s "+
				"To change it, disconnect the source first (in the dashboard, or DELETE "+
				"/api/sources/{id}/connection).", name, held, fix))
	}

	if !configSecret.IsNull() && !configSecret.IsUnknown() && !plan.SigningSecret.Equal(state.SigningSecret) {
		conflict("signing_secret", "the signing secret",
			fmt.Sprintf("Remove signing_secret from the configuration: %s issued a new one when the source was "+
				"connected, and Terraform keeps it in state.", name))
	}
	if !plan.ProviderType.IsUnknown() && !plan.ProviderType.Equal(state.ProviderType) {
		want := state.ProviderType.ValueString()
		if state.ProviderType.IsNull() {
			want = connProvider
		}
		conflict("provider_type", "the provider", fmt.Sprintf("Set provider_type = %q.", want))
	}
	if !plan.RejectInvalidSignatures.IsNull() && !plan.RejectInvalidSignatures.IsUnknown() && !plan.RejectInvalidSignatures.ValueBool() {
		conflict("reject_invalid_signatures", "signature rejection on",
			"Remove reject_invalid_signatures from the configuration, or set it to true.")
	}
	if !plan.DedupEnabled.IsNull() && !plan.DedupEnabled.IsUnknown() && !plan.DedupEnabled.ValueBool() {
		conflict("dedup_enabled", "duplicate detection on",
			"Remove dedup_enabled from the configuration, or set it to true.")
	}
	if v := knownString(plan.DedupStrategy); v != nil && *v != "" && *v != "auto" {
		conflict("dedup_strategy", "the duplicate strategy at auto",
			"Remove dedup_strategy from the configuration, or set it to \"auto\".")
	}
	if v := knownInt(plan.DedupWindowHours); v != nil && *v < connectedDedupWindowHours {
		conflict("dedup_window_hours", fmt.Sprintf("the duplicate window at %d hours", connectedDedupWindowHours),
			fmt.Sprintf("Remove dedup_window_hours from the configuration, or set it to %d.", connectedDedupWindowHours))
	}
	if v := knownString(plan.DedupCustomHeader); v != nil && *v != "" {
		conflict("dedup_custom_header", "duplicate detection without a custom header",
			"Remove dedup_custom_header from the configuration.")
	}
	if verificationMethodChanged(plan, state) && !plan.VerificationMethod.IsUnknown() {
		conflict("verification_method", "the verification method",
			fmt.Sprintf("Remove verification_method from the configuration, or set it to %q.", verificationMethodOf(state.VerificationMethod)))
	}
	if v := knownString(plan.VerificationHeader); v != nil && *v != "" && !plan.VerificationHeader.Equal(state.VerificationHeader) {
		conflict("verification_header", "the verification header", "Remove verification_header from the configuration.")
	}
}

// credentialRechecked reports whether the API re-checks, and may replace or clear, the source's
// secret in this update: on a verification_method change, and on a provider_type change of a
// source checked by its provider's signature (a header-auth credential doesn't depend on the
// provider).
func credentialRechecked(plan, state SourceResourceModel) bool {
	if verificationMethodChanged(plan, state) {
		return true
	}
	return !plan.ProviderType.Equal(state.ProviderType) && !isHeaderAuthMethod(verificationMethodOf(plan.VerificationMethod))
}

// verificationMethodChanged reports whether the plan may change the source's verification method:
// it is unknown, or names another method than state. A null state (one that predates the
// attribute) is the signature.
func verificationMethodChanged(plan, state SourceResourceModel) bool {
	if plan.VerificationMethod.IsUnknown() {
		return true
	}
	return verificationMethodOf(plan.VerificationMethod) != verificationMethodOf(state.VerificationMethod)
}

// readSigningSecret returns the source's secret for state. A source with no secret (built-in
// providers, asana/notion before the vendor issues one, an import of either) is null — never "".
// When the reveal call fails, prior is kept rather than guessing. A header-auth credential is
// stored normalized ("Bearer abc" as "abc", "user:pass" as its base64), and so is a provider's
// secret (trimmed; a chargebee or pipedrive "user:pass" as its base64), so prior is also kept when
// it is what the API would store as the revealed value.
func (r *SourceResource) readSigningSecret(ctx context.Context, source *client.Source, prior types.String) types.String {
	if !source.HasSigningSecret {
		return types.StringNull()
	}
	secret, err := r.client.RevealSourceSecret(ctx, source.ID)
	if err != nil || secret == "" {
		return prior
	}
	method := "signature"
	if source.VerificationMethod != nil {
		method = *source.VerificationMethod
	}
	provider := ""
	if source.Provider != nil {
		provider = *source.Provider
	}
	if !prior.IsNull() && !prior.IsUnknown() && storedSecretMatches(method, provider, prior.ValueString(), secret) {
		return prior
	}
	return types.StringValue(secret)
}

// readVerifyToken returns a WhatsApp source's verify token for state, and null for every other
// provider. When the read fails (e.g. an API key without write scope), prior is kept.
func (r *SourceResource) readVerifyToken(ctx context.Context, source *client.Source, prior types.String) types.String {
	if source.Provider == nil || !metaVerifyTokenProviders[*source.Provider] {
		return types.StringNull()
	}
	token, err := r.client.GetSourceVerifyToken(ctx, source.ID)
	if err != nil {
		return prior
	}
	if token == "" {
		return types.StringNull()
	}
	return types.StringValue(token)
}

// applyCreatedCredentials sets signing_secret and verify_token after create. A configured value
// is kept as planned; otherwise the create reply is the one moment the API returns them in full.
// A null in the reply (wise, wise-sandbox, aws-sns, asana, notion; any non-WhatsApp verify token)
// becomes null in state, so no attribute is left unknown after apply.
func applyCreatedCredentials(created *client.Source, state *SourceResourceModel) {
	if state.SigningSecret.IsNull() || state.SigningSecret.IsUnknown() {
		state.SigningSecret = stringPtrToValue(nonEmpty(created.SigningSecret))
	}
	if state.VerifyToken.IsNull() || state.VerifyToken.IsUnknown() {
		state.VerifyToken = stringPtrToValue(nonEmpty(created.VerifyToken))
	}
}

func buildCreateSourceRequest(ctx context.Context, plan SourceResourceModel) (client.CreateSourceRequest, diag.Diagnostics) {
	var diags diag.Diagnostics
	createReq := client.CreateSourceRequest{
		Name: plan.Name.ValueString(),
		Slug: plan.Slug.ValueString(),
	}

	createReq.Provider = knownString(plan.ProviderType)
	createReq.CatalogProvider = knownString(plan.CatalogProvider)
	createReq.Description = knownString(plan.Description)
	createReq.SigningSecret = knownString(plan.SigningSecret)
	createReq.VerifyToken = knownString(plan.VerifyToken)
	createReq.IPFilterMode = knownString(plan.IPFilterMode)
	createReq.DedupStrategy = knownString(plan.DedupStrategy)
	createReq.DedupCustomHeader = knownString(plan.DedupCustomHeader)
	createReq.RejectInvalidSignatures = knownBool(plan.RejectInvalidSignatures)
	createReq.DedupEnabled = knownBool(plan.DedupEnabled)
	createReq.TransientMode = knownBool(plan.TransientMode)
	createReq.RateLimitPerMinute = knownInt(plan.RateLimitPerMinute)
	createReq.DedupWindowHours = knownInt(plan.DedupWindowHours)
	createReq.VerificationMethod = knownString(plan.VerificationMethod)
	createReq.VerificationHeader = knownString(plan.VerificationHeader)

	diags.Append(stringListToSlice(ctx, plan.IPAllowlist, &createReq.IPAllowlist)...)
	diags.Append(stringListToSlice(ctx, plan.IPDenylist, &createReq.IPDenylist)...)
	diags.Append(stringListToSlice(ctx, plan.EncryptFields, &createReq.EncryptFields)...)
	diags.Append(stringListToSlice(ctx, plan.MaskFields, &createReq.MaskFields)...)
	diags.Append(stringListToSlice(ctx, plan.AllowedMethods, &createReq.AllowedMethods)...)
	return createReq, diags
}

// buildUpdateSourceRequest builds the PATCH body. Ordinary fields are always sent, with JSON null
// for an optional attribute removed from configuration so it is cleared rather than left behind.
// provider, signingSecret and verifyToken are sent only when they change, because the API acts on
// their mere presence: a null provider wipes the secret and the reject flag, and switching
// provider re-validates (or clears) the secret. When the provider changes, a configured secret or
// token is re-sent so it survives — and is checked against — the new provider. verificationMethod
// and verificationHeader are sent only when they change too (a connected source refuses any
// verificationHeader), with null for a header removed from configuration; a configured secret is
// re-sent with a method change, which needs the credential in the same update.
func buildUpdateSourceRequest(ctx context.Context, plan, state SourceResourceModel) (client.UpdateSourceRequest, diag.Diagnostics) {
	var diags diag.Diagnostics
	updateReq := client.UpdateSourceRequest{
		Name:                    knownString(plan.Name),
		Description:             nullableString(plan.Description),
		RejectInvalidSignatures: knownBool(plan.RejectInvalidSignatures),
		RateLimitPerMinute:      nullableInt(plan.RateLimitPerMinute),
		IsActive:                knownBool(plan.IsActive),
		IPFilterMode:            knownString(plan.IPFilterMode),
		DedupEnabled:            knownBool(plan.DedupEnabled),
		DedupStrategy:           knownString(plan.DedupStrategy),
		DedupWindowHours:        knownInt(plan.DedupWindowHours),
		DedupCustomHeader:       nullableString(plan.DedupCustomHeader),
		TransientMode:           knownBool(plan.TransientMode),
	}

	providerChanged := !plan.ProviderType.Equal(state.ProviderType)
	if providerChanged && !plan.ProviderType.IsUnknown() {
		updateReq.Provider = nullableString(plan.ProviderType)
	}
	if verificationMethodChanged(plan, state) {
		updateReq.VerificationMethod = knownString(plan.VerificationMethod)
	}
	if !plan.VerificationHeader.Equal(state.VerificationHeader) {
		updateReq.VerificationHeader = nullableString(plan.VerificationHeader)
	}
	if v := knownString(plan.SigningSecret); v != nil && (credentialRechecked(plan, state) || !plan.SigningSecret.Equal(state.SigningSecret)) {
		updateReq.SigningSecret = v
	}
	if v := knownString(plan.VerifyToken); v != nil && (providerChanged || !plan.VerifyToken.Equal(state.VerifyToken)) {
		updateReq.VerifyToken = v
	}

	updateReq.IPAllowlist = nullableList(ctx, plan.IPAllowlist, &diags)
	updateReq.IPDenylist = nullableList(ctx, plan.IPDenylist, &diags)
	updateReq.EncryptFields = nullableList(ctx, plan.EncryptFields, &diags)
	updateReq.MaskFields = nullableList(ctx, plan.MaskFields, &diags)
	updateReq.AllowedMethods = nullableList(ctx, plan.AllowedMethods, &diags)
	return updateReq, diags
}

func (r *SourceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state SourceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.DeleteSource(ctx, state.ID.ValueString())
	// A 404 means it is already gone, which is what Delete is for.
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Error deleting source", err.Error())
	}
}

func (r *SourceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// mapSourceToState copies the API's view of a source into state. It leaves signing_secret and
// verify_token alone: GET redacts both, so each operation decides where they come from.
func mapSourceToState(ctx context.Context, source *client.Source, state *SourceResourceModel, diags *diag.Diagnostics) {
	state.ID = types.StringValue(source.ID)
	state.Name = types.StringValue(source.Name)
	state.Slug = types.StringValue(source.Slug)
	state.ProviderType = stringPtrToValue(source.Provider)
	state.CatalogProvider = stringPtrToValue(source.CatalogProvider)
	state.Description = stringPtrToValue(source.Description)
	state.VerificationMethod = verificationMethodToState(source.VerificationMethod)
	state.VerificationHeader = verificationHeaderToState(state.VerificationHeader, source.VerificationHeader)
	state.HasSigningSecret = types.BoolValue(source.HasSigningSecret)
	state.VerifiesWithoutSecret = types.BoolValue(source.VerifiesWithoutSecret)
	state.AwaitingSigningSecret = types.BoolValue(source.AwaitingSigningSecret)
	state.RejectInvalidSignatures = types.BoolValue(source.RejectInvalidSignatures)
	state.IsActive = types.BoolValue(source.IsActive)
	state.IPFilterMode = types.StringValue(source.IPFilterMode)
	state.DedupEnabled = types.BoolValue(source.DedupEnabled)
	state.DedupStrategy = types.StringValue(source.DedupStrategy)
	state.DedupWindowHours = types.Int64Value(int64(source.DedupWindowHours))
	state.DedupCustomHeader = stringPtrToValue(source.DedupCustomHeader)
	state.TransientMode = types.BoolValue(source.TransientMode)
	state.IngestURL = stringPtrToValue(source.IngestURL)
	state.Connection = connectionToState(source.Connection, diags)
	if source.CreatedAt != "" {
		state.CreatedAt = types.StringValue(source.CreatedAt)
	}
	if source.UpdatedAt != "" {
		state.UpdatedAt = types.StringValue(source.UpdatedAt)
	}

	if source.RateLimitPerMinute != nil {
		state.RateLimitPerMinute = types.Int64Value(int64(*source.RateLimitPerMinute))
	} else {
		state.RateLimitPerMinute = types.Int64Null()
	}

	state.IPAllowlist = listToState(ctx, source.IPAllowlist, state.IPAllowlist, diags)
	state.IPDenylist = listToState(ctx, source.IPDenylist, state.IPDenylist, diags)
	state.EncryptFields = listToState(ctx, source.EncryptFields, state.EncryptFields, diags)
	state.MaskFields = listToState(ctx, source.MaskFields, state.MaskFields, diags)
	state.AllowedMethods = listToState(ctx, source.AllowedMethods, state.AllowedMethods, diags)
}

// connectionToState is the connection attribute for a source's connection summary, null when the
// source isn't connected.
func connectionToState(c *client.SourceConnectionSummary, diags *diag.Diagnostics) types.Object {
	if c == nil {
		return types.ObjectNull(sourceConnectionAttrTypes)
	}
	obj, d := types.ObjectValue(sourceConnectionAttrTypes, map[string]attr.Value{
		"provider":          types.StringValue(c.Provider),
		"status":            types.StringValue(c.Status),
		"environment":       types.StringValue(c.Environment),
		"reconcile_enabled": types.BoolValue(c.ReconcileEnabled),
	})
	diags.Append(d...)
	return obj
}

// Request-building helpers: known* return nil (omit) for a null or unknown value; nullable*
// return client.Null for null (send JSON null to clear) and nil only for unknown.

func knownString(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	return &s
}

func knownBool(v types.Bool) *bool {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	b := v.ValueBool()
	return &b
}

func knownInt(v types.Int64) *int {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	i := int(v.ValueInt64())
	return &i
}

func nullableString(v types.String) **string {
	switch {
	case v.IsUnknown():
		return nil
	case v.IsNull():
		return client.Null[string]()
	}
	return client.Set(v.ValueString())
}

func nullableInt(v types.Int64) **int {
	switch {
	case v.IsUnknown():
		return nil
	case v.IsNull():
		return client.Null[int]()
	}
	return client.Set(int(v.ValueInt64()))
}

// nullableList returns a pointer to the list's items; a null list points at a nil slice, which
// marshals as JSON null.
func nullableList(ctx context.Context, list types.List, diags *diag.Diagnostics) *[]string {
	if list.IsUnknown() {
		return nil
	}
	var items []string
	diags.Append(stringListToSlice(ctx, list, &items)...)
	return &items
}

// nonEmpty treats an empty string like an absent one.
func nonEmpty(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

// Helpers used across resources

func stringPtrToValue(s *string) types.String {
	if s == nil {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

func stringListToSlice(ctx context.Context, list types.List, target *[]string) diag.Diagnostics {
	if list.IsNull() || list.IsUnknown() {
		return nil
	}
	var items []string
	diags := list.ElementsAs(ctx, &items, false)
	*target = items
	return diags
}

func sliceToStringList(ctx context.Context, items []string, diags *diag.Diagnostics) types.List {
	if len(items) == 0 {
		return types.ListNull(types.StringType)
	}
	list, d := types.ListValueFrom(ctx, types.StringType, items)
	diags.Append(d...)
	return list
}

// listToState reads a list the API reports for an Optional attribute. The API answers [] both for
// a list that was never set and for one set to [], so an empty answer keeps prior (the planned
// value, or the state being refreshed) when that is itself an empty list, and is null otherwise.
// Reading an explicit [] back as null failed the apply with "Provider produced inconsistent
// result after apply".
func listToState(ctx context.Context, items []string, prior types.List, diags *diag.Diagnostics) types.List {
	if len(items) == 0 && !prior.IsNull() && !prior.IsUnknown() && len(prior.Elements()) == 0 {
		return prior
	}
	return sliceToStringList(ctx, items, diags)
}
