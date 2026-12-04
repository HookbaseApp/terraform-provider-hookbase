package resources

import (
	"context"
	"math"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A shadow route's sample_rate is a fraction from 0.0001 to 1. The API stores it in basis points
// (routes.sample_rate_bp, rounded to the nearest one: sampleRateToBp in api/src/utils/shadow.ts) and
// answers bp/10000, so a configured value finer than a basis point (0.33333) reads back rounded
// (0.3333). State keeps the configured value whenever it rounds to the stored basis point.

const (
	// sampleRateBpMax is the API's SAMPLE_RATE_BP_MAX: 10000 basis points is every event.
	sampleRateBpMax = 10_000
	// minSampleRate is the smallest rate the API documents, one basis point.
	minSampleRate = 1.0 / sampleRateBpMax
)

// sampleRateBp is rate in basis points, rounded the way the API rounds it (Math.round, which for
// these positive values rounds half up, as math.Round does).
func sampleRateBp(rate float64) int64 {
	return int64(math.Round(rate * sampleRateBpMax))
}

// sampleRateToState returns the state value for sample_rate: null when the API has none (a live
// route), prior when it is known and rounds to the same basis point as the API's, and otherwise
// the API's value, so a rate changed outside Terraform shows in the next plan.
func sampleRateToState(prior types.Float64, api *float64) types.Float64 {
	if api == nil {
		return types.Float64Null()
	}
	if !prior.IsNull() && !prior.IsUnknown() && sampleRateBp(prior.ValueFloat64()) == sampleRateBp(*api) {
		return prior
	}
	return types.Float64Value(*api)
}

// routeModeToState is mode as the API reports it, kept as sent so a value added later reads back
// unchanged. An API that predates shadow routes omits it, and every route it has is live.
func routeModeToState(mode *string) types.String {
	if mode == nil || *mode == "" {
		return types.StringValue("live")
	}
	return types.StringValue(*mode)
}

// configuredFloat64 is a float64 attribute as set in configuration, or nil when it is not set
// there. An Optional+Computed attribute's plan cannot tell the two apart once it holds the prior
// state.
func configuredFloat64(ctx context.Context, config tfsdk.Config, p path.Path, diags *diag.Diagnostics) *float64 {
	var v types.Float64
	diags.Append(config.GetAttribute(ctx, p, &v)...)
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	f := v.ValueFloat64()
	return &f
}
