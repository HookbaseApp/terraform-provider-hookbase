package resources

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

var (
	_ resource.Resource                = &SourceConnectionResource{}
	_ resource.ResourceWithImportState = &SourceConnectionResource{}
)

// SourceConnectionResource connects a source to Stripe, GitHub or Paddle (Connected Sources):
// Hookbase registers the webhook at the provider with an API key and recovers events the provider
// failed to deliver.
type SourceConnectionResource struct {
	client *client.Client
}

type SourceConnectionResourceModel struct {
	ID                  types.String `tfsdk:"id"`
	SourceID            types.String `tfsdk:"source_id"`
	ProviderType        types.String `tfsdk:"provider_type"`
	CredentialWO        types.String `tfsdk:"credential_wo"`
	CredentialWOVersion types.Int64  `tfsdk:"credential_wo_version"`
	Events              types.List   `tfsdk:"events"`
	GithubRepository    types.String `tfsdk:"github_repository"`
	GithubOrganization  types.String `tfsdk:"github_organization"`
	ReconcileEnabled    types.Bool   `tfsdk:"reconcile_enabled"`
	Environment         types.String `tfsdk:"environment"`
	Status              types.String `tfsdk:"status"`
	CredentialHint      types.String `tfsdk:"credential_hint"`
	CredentialExpiresAt types.String `tfsdk:"credential_expires_at"`
	AccountLabel        types.String `tfsdk:"account_label"`
	RemoteID            types.String `tfsdk:"remote_id"`
}

func NewSourceConnectionResource() resource.Resource {
	return &SourceConnectionResource{}
}

func (r *SourceConnectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_source_connection"
}

func (r *SourceConnectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Connects a Hookbase source to Stripe, GitHub or Paddle. Hookbase registers the webhook at the " +
			"provider with an API key, takes over the source's signing secret, and recovers events the provider " +
			"failed to deliver (recovery runs on Pro and Business plans). The key is write-only: it is sent to the " +
			"API and never stored in state, so this resource needs Terraform 1.11 or later. While connected, the " +
			"source's signing secret, provider, signature rejection and duplicate settings are fixed: leave them out " +
			"of the hookbase_source configuration.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Connection ID.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"source_id": schema.StringAttribute{
				Description: "ID of the source to connect. Changing it forces a new connection. Import with this ID.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"provider_type": schema.StringAttribute{
				Description: "stripe, github or paddle. It must match the source's provider_type when the source has " +
					"one. Changing it forces a new connection.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.OneOf("stripe", "github", "paddle"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"credential_wo": schema.StringAttribute{
				Description: "The provider API key, write-only (never stored in state). Stripe: a restricted key " +
					"(rk_live_ or rk_test_) with Webhook Endpoints: Write and Events: Read. GitHub: a fine-grained " +
					"personal access token limited to the repository or organization, with Webhooks: Read and write. " +
					"Paddle: an API key with notification_setting.write and notification.write. The key's prefix " +
					"sets environment. Terraform can't see a change to it: bump credential_wo_version to send a new key.",
				Required:  true,
				WriteOnly: true,
				Sensitive: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 300),
				},
			},
			"credential_wo_version": schema.Int64Attribute{
				Description: "Change this (for example increment it) to send credential_wo again, replacing the stored " +
					"key in place. The replacement must be for the same provider account and environment.",
				Optional: true,
			},
			"events": schema.ListAttribute{
				Description: "Event types to subscribe the webhook to, in the provider's names (invoice.paid, " +
					"pull_request, transaction.completed). Omit, or [\"*\"], for every event. Changing it forces a new " +
					"connection. Not read back after an import, because Paddle stores \"*\" as the names it stood for.",
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Validators: []validator.List{
					listvalidator.SizeBetween(1, 300),
					listvalidator.ValueStringsAre(stringvalidator.LengthBetween(1, 100)),
				},
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
					listplanmodifier.RequiresReplaceIf(eventsChanged, "Changing the events forces a new connection.",
						"Changing the events forces a new connection."),
				},
			},
			"github_repository": schema.StringAttribute{
				Description: "GitHub only: the repository as owner/repo. Set this or github_organization. Changing it " +
					"forces a new connection.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(3, 140),
					stringvalidator.ConflictsWith(path.MatchRoot("github_organization")),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"github_organization": schema.StringAttribute{
				Description: "GitHub only: an organization, for a webhook on all its repositories. Changing it forces a " +
					"new connection.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 39),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"reconcile_enabled": schema.BoolAttribute{
				Description: "Whether recovery of missed events is on. A connection starts with it on; true needs a Pro " +
					"or Business plan. When not configured, the API's value is kept.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"environment": schema.StringAttribute{
				Description: "live or test (Stripe), live (GitHub), live or sandbox (Paddle), from the key.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"status": schema.StringAttribute{
				Description: "pending, active, error (the last recovery run failed) or credential_invalid (the provider " +
					"refused the stored key: bump credential_wo_version with a new one).",
				Computed: true,
			},
			"credential_hint": schema.StringAttribute{
				Description: "The key's prefix and last 4 characters.",
				Computed:    true,
			},
			"credential_expires_at": schema.StringAttribute{
				Description: "When the key expires, where the provider says (GitHub fine-grained tokens).",
				Computed:    true,
			},
			"account_label": schema.StringAttribute{
				Description: "The provider account: \"Stripe (live mode)\", the GitHub owner/repo or organization, " +
					"\"Paddle (sandbox)\".",
				Computed: true,
			},
			"remote_id": schema.StringAttribute{
				Description: "The provider's ID for the webhook Hookbase registered.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// eventsChanged replaces the connection for an events change, except right after an import, when
// events is null in state (see Read): the configured list is then recorded without a change.
func eventsChanged(_ context.Context, req planmodifier.ListRequest, resp *listplanmodifier.RequiresReplaceIfFuncResponse) {
	resp.RequiresReplace = !req.StateValue.IsNull() && !req.PlanValue.IsUnknown() && !req.PlanValue.Equal(req.StateValue)
}

func (r *SourceConnectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *SourceConnectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan SourceConnectionResourceModel
	var credential types.String
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("credential_wo"), &credential)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if credential.IsNull() || credential.IsUnknown() || credential.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(path.Root("credential_wo"), "Missing provider key",
			"credential_wo must be set to connect the source.")
		return
	}
	sourceID := plan.SourceID.ValueString()

	existing, err := r.client.GetSourceConnection(ctx, sourceID)
	if err != nil {
		resp.Diagnostics.AddError("Error reading the source's connection", err.Error())
		return
	}
	if existing != nil {
		resp.Diagnostics.AddError("Source already connected",
			fmt.Sprintf("Source %s is already connected to %s. Import the connection instead: "+
				"terraform import <address> %s", sourceID, providerLabel(existing.Provider), sourceID))
		return
	}

	connectReq := client.ConnectSourceRequest{
		Provider:           plan.ProviderType.ValueString(),
		Credential:         credential.ValueString(),
		GithubRepository:   knownString(plan.GithubRepository),
		GithubOrganization: knownString(plan.GithubOrganization),
	}
	resp.Diagnostics.Append(stringListToSlice(ctx, plan.Events, &connectReq.Events)...)
	if resp.Diagnostics.HasError() {
		return
	}

	conn, warnings, err := r.client.ConnectSource(ctx, sourceID, connectReq)
	if err != nil {
		// The connect was sent once; when its outcome is unknown, the connection may exist.
		var found *client.SourceConnection
		if outcomeUnknown(err) {
			found, _ = r.client.GetSourceConnection(ctx, sourceID)
		}
		if found == nil || found.Provider != connectReq.Provider {
			resp.Diagnostics.AddError("Error connecting the source", connectErrorDetail(err))
			return
		}
		resp.Diagnostics.AddWarning("Connect outcome confirmed by reading it back",
			fmt.Sprintf("The connect request failed (%s), but the connection exists, so it is recorded.", err))
		conn = found
	}
	for _, w := range warnings {
		resp.Diagnostics.AddWarning("Connected with a warning", w)
	}

	// A connection starts with recovery on; turn it off when configured so.
	if v := knownBool(plan.ReconcileEnabled); v != nil && *v != conn.ReconcileEnabled {
		updated, err := r.client.UpdateSourceConnection(ctx, sourceID, client.UpdateSourceConnectionRequest{ReconcileEnabled: v})
		if err != nil {
			// The connection exists: record it, so a retry doesn't try to connect again.
			resp.Diagnostics.AddError("Error setting reconcile_enabled after connecting", err.Error())
		} else {
			conn = updated
		}
	}

	mapSourceConnectionToState(conn, &plan)
	if plan.Events.IsUnknown() {
		plan.Events = sliceToStringList(ctx, conn.Events, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *SourceConnectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state SourceConnectionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	conn, err := r.client.GetSourceConnection(ctx, state.SourceID.ValueString())
	if client.IsNotFound(err) || (err == nil && conn == nil) {
		// The source was deleted, or disconnected outside Terraform.
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error reading the source's connection", err.Error())
		return
	}

	mapSourceConnectionToState(conn, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *SourceConnectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state SourceConnectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	updateReq, diags := buildUpdateSourceConnectionRequest(ctx, plan, state, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	sourceID := plan.SourceID.ValueString()
	var conn *client.SourceConnection
	var err error
	if updateReq.Credential != nil || updateReq.ReconcileEnabled != nil {
		conn, err = r.client.UpdateSourceConnection(ctx, sourceID, updateReq)
	} else {
		conn, err = r.client.GetSourceConnection(ctx, sourceID)
		if err == nil && conn == nil {
			err = fmt.Errorf("the source is no longer connected")
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error updating the source's connection", connectErrorDetail(err))
		return
	}

	mapSourceConnectionToState(conn, &plan)
	if plan.Events.IsUnknown() {
		plan.Events = sliceToStringList(ctx, conn.Events, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// buildUpdateSourceConnectionRequest sends the key when credential_wo_version changed from a known
// value (a null prior value follows an import, where the key in configuration is the one already
// stored), and reconcileEnabled when it changed.
func buildUpdateSourceConnectionRequest(ctx context.Context, plan, state SourceConnectionResourceModel, config interface {
	GetAttribute(context.Context, path.Path, interface{}) diag.Diagnostics
}) (client.UpdateSourceConnectionRequest, diag.Diagnostics) {
	var diags diag.Diagnostics
	var req client.UpdateSourceConnectionRequest
	if !state.CredentialWOVersion.IsNull() && !plan.CredentialWOVersion.IsNull() && !plan.CredentialWOVersion.Equal(state.CredentialWOVersion) {
		var credential types.String
		diags.Append(config.GetAttribute(ctx, path.Root("credential_wo"), &credential)...)
		if v := knownString(credential); v != nil && *v != "" {
			req.Credential = v
		} else {
			diags.AddAttributeError(path.Root("credential_wo"), "Missing provider key",
				"credential_wo_version changed, so credential_wo must hold the replacement key.")
		}
	}
	if v := knownBool(plan.ReconcileEnabled); v != nil && !plan.ReconcileEnabled.Equal(state.ReconcileEnabled) {
		req.ReconcileEnabled = v
	}
	return req, diags
}

func (r *SourceConnectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state SourceConnectionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	result, err := r.client.DisconnectSource(ctx, state.SourceID.ValueString())
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error disconnecting the source", err.Error())
		return
	}
	if !result.RemoteRemoved {
		msg := "Hookbase couldn't remove the provider's webhook."
		if result.Message != nil && *result.Message != "" {
			msg = *result.Message
		}
		if result.Retrying {
			msg += " Hookbase keeps trying in the background."
		}
		resp.Diagnostics.AddWarning("Provider webhook not removed yet", msg)
	}
}

func (r *SourceConnectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("source_id"), req, resp)
}

// mapSourceConnectionToState copies the API's view of a connection into state. events is left
// alone (Create and Update set it): Paddle stores "*" as the names it stood for, so reading it back
// would replace a connection configured with ["*"].
func mapSourceConnectionToState(conn *client.SourceConnection, state *SourceConnectionResourceModel) {
	state.ID = types.StringValue(conn.ID)
	state.ProviderType = types.StringValue(conn.Provider)
	state.ReconcileEnabled = types.BoolValue(conn.ReconcileEnabled)
	state.Environment = types.StringValue(conn.Environment)
	state.Status = types.StringValue(conn.Status)
	state.CredentialHint = types.StringValue(conn.CredentialHint)
	state.CredentialExpiresAt = stringPtrToValue(conn.CredentialExpiresAt)
	state.AccountLabel = stringPtrToValue(conn.AccountLabel)
	state.RemoteID = stringPtrToValue(conn.RemoteID)
	state.GithubRepository = types.StringNull()
	state.GithubOrganization = types.StringNull()
	if t := conn.GithubTarget; t != nil {
		switch t.Kind {
		case "repo":
			state.GithubRepository = types.StringValue(t.Owner + "/" + t.Repo)
		case "org":
			state.GithubOrganization = types.StringValue(t.Org)
		}
	}
	// Write-only: never in state.
	state.CredentialWO = types.StringNull()
}

// outcomeUnknown reports whether a failed connect may still have connected the source: the API said
// so (503 CONNECT_OUTCOME_UNKNOWN), or no answer arrived (a timeout or dropped connection).
func outcomeUnknown(err error) bool {
	if client.HasCode(err, "CONNECT_OUTCOME_UNKNOWN") {
		return true
	}
	var se *client.StatusError
	return !errors.As(err, &se)
}

// connectErrorDetail adds what to do for the API's connect error codes.
func connectErrorDetail(err error) string {
	msg := err.Error()
	switch {
	case client.HasCode(err, "RATE_LIMITED"):
		var se *client.StatusError
		if errors.As(err, &se) && se.RetryAfter > 0 {
			msg += fmt.Sprintf(" Connect attempts are limited to 10 an hour; try again in %d seconds.", se.RetryAfter)
		}
	case client.HasCode(err, "PROVIDER_PERMISSION_DENIED"):
		msg += " Give the key the permissions credential_wo describes."
	case client.HasCode(err, "PROVIDER_CREDENTIAL_INVALID"):
		msg += " The provider refused the key: check it and bump credential_wo_version with a valid one."
	case client.HasCode(err, "CONNECT_OUTCOME_UNKNOWN"):
		msg += " Run terraform refresh or import the connection if it was made."
	}
	return msg
}

func providerLabel(p string) string {
	if name, ok := connectionProviderNames[p]; ok {
		return name
	}
	return p
}
