// Package backups implements EZGH Backups resources: vaults, and the plans that back resources up
// into them. Recovery points and restores are actions, not declarations: this package has neither.
package backups

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const service = "backups"

// Preview is whether Backups resources are served: only with EZGHCLOUD_PREVIEW_BACKUPS=1 (the tests
// set it) until EZGH Backups launches, so releases and their Registry docs leave them out. At launch,
// drop it, add the service to the provider's endpoints description and run make docs.
func Preview() bool { return os.Getenv("EZGHCLOUD_PREVIEW_BACKUPS") == "1" }

func Resources() []func() resource.Resource {
	if !Preview() {
		return nil
	}
	return []func() resource.Resource{
		func() resource.Resource { return &vaultResource{} },
		func() resource.Resource { return &planResource{} },
	}
}

var (
	prefixedID = regexp.MustCompile(`^[a-z]+_[a-z0-9]{12}$`)
	keep       = []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	replace    = []planmodifier.String{stringplanmodifier.RequiresReplace()}
)

func computed(description string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: description, PlanModifiers: keep}
}
func tagsAttribute() schema.MapAttribute {
	return schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType, Description: "Resource tags.",
		Default: mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{}))}
}

var (
	// slowTimeout is for the routes that may take the API two minutes: creating and changing a vault or a plan.
	slowTimeout = 130 * time.Second
	retryPause  = 2 * time.Second
)

// write sends a change, and sends it again with the same Idempotency-Key when its answer was lost or the
// API is still working on it. Every Backups write takes the key.
func write(ctx context.Context, c *client.Client, method, path string, body any) (*client.Response, error) {
	key, start := http.Header{"Idempotency-Key": {rand.Text()}}, time.Now()
	for try := 1; ; try++ {
		out, err := c.DoWithHeaders(ctx, service, method, path, body, key)
		if !unanswered(err) || (try >= 3 && (!stillWorking(err) || time.Since(start) > slowTimeout)) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryPause):
		}
	}
}

func stillWorking(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && e.Code == "idempotency_in_progress"
}

// unanswered is whether a write that failed with err may still have been, or be, carried out.
func unanswered(err error) bool {
	var e *client.Error
	return errors.As(err, new(client.NoAnswerError)) || stillWorking(err) || (errors.As(err, &e) && e.StatusCode >= 500)
}

// operationResourceID is the slug that ends the operation target's resource name.
func operationResourceID(body []byte) (string, error) {
	var v struct{ Target struct{ ResourceName string } }
	if err := json.Unmarshal(body, &v); err != nil {
		return "", errors.New("invalid operation response")
	}
	rn := v.Target.ResourceName
	id := rn[strings.LastIndexAny(rn, ":/")+1:]
	if !prefixedID.MatchString(id) {
		return "", errors.New("operation response omitted the assigned resource identity")
	}
	return id, nil
}
func operationID(out *client.Response) types.String {
	var v struct{ ID string }
	if out.Decode(&v) != nil {
		return types.StringValue("")
	}
	return types.StringValue(v.ID)
}
func waitResponse(ctx context.Context, c *client.Client, out *client.Response) error {
	location := out.Header.Get("Location")
	if location == "" {
		return errors.New("accepted operation omitted Location; resource identity retained")
	}
	return c.Wait(ctx, service, location)
}

// stringMap is never nil: the API takes {} for no tags, not null.
func stringMap(ctx context.Context, v types.Map) (map[string]string, diag.Diagnostics) {
	out := map[string]string{}
	if v.IsNull() {
		return out, nil
	}
	d := v.ElementsAs(ctx, &out, false)
	return out, d
}
func mapValue(ctx context.Context, v map[string]string) types.Map {
	if v == nil {
		v = map[string]string{}
	}
	out, _ := types.MapValueFrom(ctx, types.StringType, v)
	return out
}
func known(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// setKnown saves m with every value still unknown set to null, so identity survives a failed apply.
func setKnown(ctx context.Context, s *tfsdk.State, m any) diag.Diagnostics {
	d := s.Set(ctx, m)
	if d.HasError() {
		return d
	}
	raw, err := tftypes.Transform(s.Raw, func(_ *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if !v.IsKnown() {
			return tftypes.NewValue(v.Type(), nil), nil
		}
		return v, nil
	})
	if err != nil {
		d.AddError("Cannot save resource state", err.Error())
		return d
	}
	s.Raw = raw
	return d
}
func configure(data any, d *diag.Diagnostics, c **client.Client) {
	if data == nil {
		return
	}
	v, ok := data.(*client.Client)
	if !ok {
		d.AddError("Invalid provider configuration", "Expected an EZGH Cloud API client.")
		return
	}
	*c = v
}

// apiError adds backups-api's own message and extras (the resources it refused); an access denial
// keeps the provider's rule of naming only the permission.
func apiError(d *diag.Diagnostics, summary string, err error) {
	detail := err.Error()
	var e *client.Error
	if errors.As(err, &e) && e.Code != "access_denied" {
		detail += "\n" + e.Message
		for _, k := range slices.Sorted(maps.Keys(e.Details)) {
			detail += "\n" + k + ": " + string(e.Details[k])
		}
	}
	var o *client.OperationError
	if errors.As(err, &o) && o.Message != "" {
		detail += "\n" + o.Message
	}
	d.AddError(summary, detail)
}

const requestFailed = "EZGH Cloud API request failed"

// confirmedMissing tells a missing resource from a hidden or inaccessible project.
func confirmedMissing(ctx context.Context, c *client.Client, project string, err error) (bool, error) {
	var e *client.Error
	if !errors.As(err, &e) || e.StatusCode != 404 {
		return false, err
	}
	if _, parentErr := c.Do(ctx, "orgs", "GET", client.OrgPath(c.OrganizationID, "projects", project), nil); parentErr != nil {
		return false, fmt.Errorf("cannot confirm resource absence because its project is inaccessible: %w", parentErr)
	}
	return true, nil
}
func validateOrg(org types.String, c *client.Client, d *diag.Diagnostics) bool {
	if c == nil {
		d.AddError("Provider not configured", "Configure the EZGH Cloud provider before using resources.")
		return false
	}
	if known(org) && org.ValueString() != c.OrganizationID {
		d.AddError("Organization mismatch", "The resource organization_id must match the configured provider organization.")
		return false
	}
	return true
}

const defaultTimeout = "60m"

func timeoutContext(ctx context.Context, v types.String, d *diag.Diagnostics) (context.Context, context.CancelFunc) {
	s := v.ValueString()
	if s == "" {
		s = defaultTimeout
	}
	duration, err := time.ParseDuration(s)
	if err != nil || duration <= 0 {
		d.AddError("Invalid operation timeout", "operation_timeout must be a positive duration, for example 60m")
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, duration)
}

// importState takes organization_id/project_id/<prefix>….
func importState(ctx context.Context, c *client.Client, prefix string, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || !strings.HasPrefix(parts[2], prefix) || !prefixedID.MatchString(parts[2]) {
		resp.Diagnostics.AddError("Invalid import identifier", "Expected organization_id/project_id/"+prefix+"<12-character ID>.")
		return
	}
	if c != nil && parts[0] != c.OrganizationID {
		resp.Diagnostics.AddError("Organization mismatch", "Import organization must match the configured provider.")
		return
	}
	for i, k := range []string{"organization_id", "project_id", "id"} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(k), parts[i])...)
	}
}
