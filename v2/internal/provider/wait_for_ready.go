package provider

import (
	"context"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/runpod/go-sdk/v2/wait"
)

// waitForReadyDescription is the shared wording of the wait_for_ready attribute;
// each resource adds what its own wait covers.
const waitForReadyDescription = "Wait until the container is up before the apply finishes, instead of when the API accepts the change. " +
	"Null and false both skip the wait. The wait is bounded by the `timeouts` block (10 minutes by default). " +
	"If it fails on create, the resource is saved in state but tainted, so the next apply replaces it; if it fails on update, the change is saved and the apply reports the error. "

func waitForReadyAttribute(extra string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional:    true,
		Description: waitForReadyDescription + extra,
	}
}

// waitEnabled reports whether the configuration asks for a wait. There is no
// default, so a resource that never set the attribute plans no change on
// upgrade.
func waitEnabled(v types.Bool) bool {
	return !v.IsNull() && !v.IsUnknown() && v.ValueBool()
}

// waitBudget reads how long a create or an update may wait.
func waitBudget(ctx context.Context, t timeouts.Value, update bool) (time.Duration, diag.Diagnostics) {
	if update {
		return t.Update(ctx, wait.DefaultTimeout)
	}
	return t.Create(ctx, wait.DefaultTimeout)
}

func waitFailure(resource string, err error) diag.Diagnostic {
	return diag.NewErrorDiagnostic("Waiting for the "+resource+" to become ready failed", err.Error())
}

// waitProgress logs every poll at debug level, so a long wait leaves a trace
// under TF_LOG=debug.
func waitProgress(ctx context.Context, resource string) wait.Option {
	return wait.WithProgress(func(s wait.State) {
		tflog.Debug(ctx, "waiting for "+resource, map[string]any{
			"ready":   s.Ready,
			"detail":  s.Detail,
			"elapsed": s.Elapsed.Round(time.Second).String(),
		})
	})
}
