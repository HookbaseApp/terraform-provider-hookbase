package resources

import (
	"context"
	"encoding/json"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

var (
	_ resource.Resource                = &FilterResource{}
	_ resource.ResourceWithImportState = &FilterResource{}
)

type FilterResource struct {
	client *client.Client
}

type FilterResourceModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Slug        types.String `tfsdk:"slug"`
	Description types.String `tfsdk:"description"`
	Conditions  types.String `tfsdk:"conditions"`
	Logic       types.String `tfsdk:"logic"`
	IsActive    types.Bool   `tfsdk:"is_active"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

func NewFilterResource() resource.Resource {
	return &FilterResource{}
}

func (r *FilterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_filter"
}

func (r *FilterResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Hookbase filter.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Filter ID.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Filter name.",
				Required:    true,
			},
			"slug": schema.StringAttribute{
				Description: "URL-safe identifier. Auto-generated from name if not provided. Changing this forces a new resource. The API refuses to delete a filter that routes use, so before changing it on such a filter, add `lifecycle { create_before_destroy = true }`.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"description": schema.StringAttribute{
				Description: "Filter description.",
				Optional:    true,
			},
			"conditions": schema.StringAttribute{
				Description: "JSON string of conditions array. Each condition has field, operator, and value. " +
					"The API refuses a `regex` condition that can backtrack catastrophically with a 400 that gives " +
					"the reason, on create and on any update (the provider sends the conditions with every update); " +
					"rewrite it so each piece of text can match only one way, e.g. `^(\\w+\\s?)*$` as `^(\\w+\\s)*\\w*$`.",
				Required: true,
			},
			"logic": schema.StringAttribute{
				Description: "Logic operator for combining conditions: AND or OR.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("AND"),
			},
			"is_active": schema.BoolAttribute{
				Description: "Whether the filter is on. Defaults to true. While it is off, a route that uses it " +
					"through `filter_id` and has no `filter_conditions` of its own stops applying it and forwards " +
					"every event that passes the route's schema, which can mean more deliveries. A route's inline " +
					"`filter_conditions` are not affected. The API creates every filter on, so a filter " +
					"configured with `false` is created and then turned off with a second request.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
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

func (r *FilterResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *FilterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan FilterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createReq := client.CreateFilterRequest{
		Name:       plan.Name.ValueString(),
		Conditions: json.RawMessage(plan.Conditions.ValueString()),
	}

	if !plan.Slug.IsNull() && !plan.Slug.IsUnknown() {
		createReq.Slug = plan.Slug.ValueString()
	}
	if !plan.Description.IsNull() {
		v := plan.Description.ValueString()
		createReq.Description = &v
	}
	if !plan.Logic.IsNull() {
		v := plan.Logic.ValueString()
		createReq.Logic = &v
	}

	created, err := r.client.CreateFilter(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError("Error creating filter", err.Error())
		return
	}

	// POST refuses isActive: false (a filter is created on), so a filter configured off is turned
	// off with a PATCH. If that fails the filter exists, and on: it is kept in state with the error,
	// which Terraform records as tainted, so the next apply replaces it instead of failing on the
	// taken slug. Nothing uses it yet, since resources that refer to it wait for this one.
	if !plan.IsActive.IsNull() && !plan.IsActive.IsUnknown() && !plan.IsActive.ValueBool() {
		off := false
		if err := r.client.UpdateFilter(ctx, created.ID, client.UpdateFilterRequest{IsActive: &off}); err != nil {
			resp.Diagnostics.AddError("Error turning off filter after create",
				"The filter was created, but turning it off failed, so it is on. It is kept in state as "+
					"tainted, and the next apply replaces it. "+err.Error())
			filter, getErr := r.client.GetFilter(ctx, created.ID)
			if getErr != nil {
				// The create reply has no timestamps.
				filter = created
				if plan.CreatedAt.IsUnknown() {
					plan.CreatedAt = types.StringNull()
				}
				if plan.UpdatedAt.IsUnknown() {
					plan.UpdatedAt = types.StringNull()
				}
			}
			mapFilterToState(filter, &plan, &resp.Diagnostics)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			return
		}
	}

	// Re-read to get full object with timestamps
	filter, err := r.client.GetFilter(ctx, created.ID)
	if err != nil {
		resp.Diagnostics.AddError("Error reading filter after create", err.Error())
		return
	}

	mapFilterToState(filter, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FilterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state FilterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	filter, err := r.client.GetFilter(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		// Deleted outside Terraform: dropped from state, so the next plan creates it again.
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error reading filter", err.Error())
		return
	}

	mapFilterToState(filter, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *FilterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state FilterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// PATCH answers {success:true} only, so the filter is read back for state.
	if err := r.client.UpdateFilter(ctx, plan.ID.ValueString(), buildUpdateFilterRequest(&plan, &state)); err != nil {
		resp.Diagnostics.AddError("Error updating filter", err.Error())
		return
	}

	filter, err := r.client.GetFilter(ctx, plan.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading filter after update", err.Error())
		return
	}

	mapFilterToState(filter, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// buildUpdateFilterRequest builds the PATCH body. conditions are sent with every update, so the API
// checks them each time. A description removed from configuration is sent as "", which the API
// stores as no description. is_active is sent every time (it always has a value, true by default),
// so a filter turned off or on outside Terraform goes back to the configured value.
func buildUpdateFilterRequest(plan, state *FilterResourceModel) client.UpdateFilterRequest {
	updateReq := client.UpdateFilterRequest{
		Name:     knownString(plan.Name),
		Logic:    knownString(plan.Logic),
		IsActive: knownBool(plan.IsActive),
	}
	switch {
	case !plan.Description.IsNull() && !plan.Description.IsUnknown():
		v := plan.Description.ValueString()
		updateReq.Description = &v
	case plan.Description.IsNull() && !state.Description.IsNull():
		empty := ""
		updateReq.Description = &empty
	}
	if !plan.Conditions.IsNull() && !plan.Conditions.IsUnknown() {
		updateReq.Conditions = json.RawMessage(plan.Conditions.ValueString())
	}
	return updateReq
}

func (r *FilterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state FilterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.DeleteFilter(ctx, state.ID.ValueString())
	// A 404 means it is already gone, which is what Delete is for.
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Error deleting filter", err.Error())
	}
}

func (r *FilterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func mapFilterToState(filter *client.Filter, state *FilterResourceModel, _ *diag.Diagnostics) {
	state.ID = types.StringValue(filter.ID)
	state.Name = types.StringValue(filter.Name)
	state.Slug = types.StringValue(filter.Slug)
	state.Description = stringPtrToValue(filter.Description)

	// Normalize conditions JSON: unwrap double-encoding and re-serialize for consistent ordering
	conditions := filter.Conditions
	// Unwrap if double-encoded (DB returns string-within-JSON)
	if len(conditions) > 0 && conditions[0] == '"' {
		var unwrapped string
		if json.Unmarshal(conditions, &unwrapped) == nil {
			conditions = json.RawMessage(unwrapped)
		}
	}
	// Re-parse and re-marshal to normalize key order and spacing
	var parsed interface{}
	if json.Unmarshal(conditions, &parsed) == nil {
		if normalized, err := json.Marshal(parsed); err == nil {
			conditions = normalized
		}
	}
	state.Conditions = types.StringValue(string(conditions))

	state.Logic = types.StringValue(filter.Logic)
	state.IsActive = types.BoolValue(filter.Active())
	if filter.CreatedAt != "" {
		state.CreatedAt = types.StringValue(filter.CreatedAt)
	}
	if filter.UpdatedAt != "" {
		state.UpdatedAt = types.StringValue(filter.UpdatedAt)
	}
}
