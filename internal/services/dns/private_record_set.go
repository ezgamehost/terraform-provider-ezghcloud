package dns

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/validate"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type privateRecordModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	ProjectID      types.String `tfsdk:"project_id"`
	ZoneID         types.String `tfsdk:"zone_id"`
	Name           types.String `tfsdk:"name"`
	Type           types.String `tfsdk:"type"`
	TTL            types.Int64  `tfsdk:"ttl"`
	Values         types.Set    `tfsdk:"values"`
}

type privateRecordResource struct{ privateResource }

func (*privateRecordResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_private_record_set"
}
func (*privateRecordResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	a := privateBase("Record set key (zone_id/name/TYPE).")
	a["zone_id"] = privateRef("pzn", "Private zone ID (pzn_).")
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	a["name"] = schema.StringAttribute{Required: true, Description: "Lowercase name relative to the zone, @ for the apex or a wildcard such as *.apps. Changing it replaces the set.", Validators: []validator.String{validate.Name{Record: true}}, PlanModifiers: replace}
	a["type"] = schema.StringAttribute{Required: true, Description: "A, AAAA, CNAME, TXT, MX, SRV or CAA. Changing it replaces the set.", PlanModifiers: replace}
	a["ttl"] = schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(60), Description: "TTL in seconds from 5 to 86400. Defaults to 60."}
	a["values"] = schema.SetAttribute{Required: true, ElementType: types.StringType, Description: "Complete set of values for this owner and type. Use plain text for TXT records."}
	resp.Schema = schema.Schema{Description: "Manage one record set in a private zone. Import an existing set before managing it. Writes are conditional on the zone revision and preserve other sets.", Attributes: a}
}

func privateType(t string) bool {
	switch t {
	case "A", "AAAA", "CNAME", "TXT", "MX", "SRV", "CAA":
		return true
	}
	return false
}
func (*privateRecordResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m privateRecordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if known(m.Type) && !privateType(m.Type.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("type"), "Invalid private record type", "Use A, AAAA, CNAME, TXT, MX, SRV or CAA.")
	}
	if known(m.TTL) && (m.TTL.ValueInt64() < 5 || m.TTL.ValueInt64() > 86400) {
		resp.Diagnostics.AddAttributeError(path.Root("ttl"), "Invalid TTL", "Use a TTL of 5 to 86400 seconds.")
	}
	if known(m.Values) {
		if len(m.Values.Elements()) == 0 {
			resp.Diagnostics.AddAttributeError(path.Root("values"), "Missing record values", "Specify at least one record value.")
		}
		for _, v := range m.Values.Elements() {
			if v.IsNull() {
				resp.Diagnostics.AddAttributeError(path.Root("values"), "Invalid record value", "A value cannot be null.")
				break
			}
		}
	}
	if m.Type.ValueString() == "CNAME" && (m.Name.ValueString() == "@" || known(m.Values) && len(m.Values.Elements()) != 1) {
		resp.Diagnostics.AddAttributeError(path.Root("type"), "Invalid CNAME", "Use one target and a name below the zone apex.")
	}
}

var recordsETag = regexp.MustCompile(`^"[^"[:cntrl:] ]+"$`)

// The signed cursor belongs to one revision. Never infer absence from a
// partial page, a mismatched ETag, a missing envelope field or a repeated cursor.
func (m privateRecordModel) find(ctx context.Context, c *client.Client) (*recordSetView, string, error) {
	// Each Terraform resource scans independently. Use the largest page
	// supported by DNS on the first request and every cursor continuation.
	base := privatePath(c, m.ProjectID.ValueString(), m.ZoneID.ValueString(), "records") + "?limit=100"
	p, tag := base, ""
	seen := map[string]bool{}
	for {
		res, err := c.Do(ctx, service, "GET", p, nil)
		if err != nil {
			return nil, "", err
		}
		current := res.Header.Get("ETag")
		if !recordsETag.MatchString(current) || tag != "" && current != tag {
			return nil, "", errors.New("missing or inconsistent private records ETag. Refresh and try again")
		}
		tag = current
		var page struct {
			Records    []recordSetView
			NextCursor json.RawMessage
		}
		if err := res.Decode(&page); err != nil {
			return nil, "", err
		}
		var cursor *string
		if page.Records == nil || json.Unmarshal(page.NextCursor, &cursor) != nil {
			return nil, "", errors.New("invalid private records page")
		}
		for _, record := range page.Records {
			if record.Name == "" || record.Type == "" || record.TTL < 5 || record.TTL > 86400 || len(record.Values) == 0 {
				return nil, "", errors.New("incomplete private DNS record")
			}
			if record.Name == m.Name.ValueString() && record.Type == m.Type.ValueString() {
				return &record, tag, nil
			}
		}
		if cursor == nil {
			return nil, tag, nil
		}
		if *cursor == "" || seen[*cursor] {
			return nil, "", errors.New("empty or repeated private DNS records cursor")
		}
		seen[*cursor] = true
		p = base + "&cursor=" + url.QueryEscape(*cursor)
	}
}

// Terraform can apply many record resources concurrently. Serialize only the
// read/write pairs in the same zone in this process. The ETag still protects
// against concurrent writes by all other clients.
var privateWriters struct {
	sync.Mutex
	zones map[string]chan struct{}
}

func lockPrivateZone(ctx context.Context, zone string) (func(), error) {
	for {
		privateWriters.Lock()
		if privateWriters.zones == nil {
			privateWriters.zones = make(map[string]chan struct{})
		}
		wait, busy := privateWriters.zones[zone]
		if !busy {
			ch := make(chan struct{})
			privateWriters.zones[zone] = ch
			privateWriters.Unlock()
			return func() {
				privateWriters.Lock()
				delete(privateWriters.zones, zone)
				close(ch)
				privateWriters.Unlock()
			}, nil
		}
		privateWriters.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (m privateRecordModel) matches(ctx context.Context, current *recordSetView) bool {
	if current == nil || current.TTL != m.TTL.ValueInt64() {
		return false
	}
	values, d := types.SetValueFrom(ctx, types.StringType, current.Values)
	return !d.HasError() && values.Equal(m.Values)
}

func (r *privateRecordResource) change(ctx context.Context, prior, plan *privateRecordModel) error {
	m := plan
	if m == nil {
		m = prior
	}
	zone := m.ZoneID.ValueString()
	unlock, err := lockPrivateZone(ctx, zone)
	if err != nil {
		return err
	}
	defer unlock()
	change := map[string]any{"action": "delete", "name": m.Name.ValueString(), "type": m.Type.ValueString()}
	if plan != nil {
		var values []string
		if d := plan.Values.ElementsAs(ctx, &values, false); d.HasError() {
			return errors.New("invalid private DNS record values")
		}
		slices.Sort(values)
		change["action"], change["values"], change["ttl"] = "upsert", values, plan.TTL.ValueInt64()
	}
	for attempt := 0; ; attempt++ {
		current, tag, err := m.find(ctx, r.client)
		var e *client.Error
		if attempt == 0 && errors.As(err, &e) && e.StatusCode == http.StatusBadRequest && e.Code == "invalid_cursor" {
			// A new revision invalidates the signed cursor. Restart at page
			// one with the same single retry budget as an If-Match conflict.
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case prior == nil && current != nil:
			return errors.New("private record set already exists. Import it before managing it")
		case plan == nil && current == nil:
			return nil
		case prior != nil && !prior.matches(ctx, current):
			return errors.New("private record set changed since the plan. Refresh and review a new plan")
		}
		res, err := r.client.DoWithHeaders(ctx, service, "POST", privatePath(r.client, m.ProjectID.ValueString(), zone, "records", "changes"),
			map[string]any{"changes": []any{change}}, http.Header{"If-Match": {tag}})
		if attempt == 0 && errors.As(err, &e) && e.StatusCode == http.StatusPreconditionFailed {
			// An unrelated update can move the revision. Check the exact
			// planned prior state again before using a fresh ETag once.
			continue
		}
		if err != nil {
			return err
		}
		var accepted struct{ Revision, DeliveryStatus string }
		if err = res.Decode(&accepted); err != nil {
			return err
		}
		if !privateRevision.MatchString(accepted.Revision) || accepted.Revision == "0" || accepted.DeliveryStatus == "" {
			return errors.New("invalid private records change receipt")
		}
		return nil
	}
}

func (m *privateRecordModel) identity(c *client.Client) {
	m.ID = types.StringValue(strings.Join([]string{m.ZoneID.ValueString(), m.Name.ValueString(), m.Type.ValueString()}, "/"))
	m.OrganizationID = types.StringValue(c.OrganizationID)
}
func (r *privateRecordResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m privateRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	if err := r.change(ctx, nil, &m); err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	m.identity(r.client)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
func (r *privateRecordResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m privateRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	record, _, err := m.find(ctx, r.client)
	if err != nil {
		if check := verifyZoneAbsent(ctx, r.client, m.ProjectID.ValueString(), m.ZoneID.ValueString(), err); check != nil {
			apiError(&resp.Diagnostics, check)
			return
		}
	}
	if record == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	m.identity(r.client)
	m.TTL = types.Int64Value(record.TTL)
	values, d := types.SetValueFrom(ctx, types.StringType, record.Values)
	resp.Diagnostics.Append(d...)
	m.Values = values
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *privateRecordResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan privateRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !r.ready(&resp.Diagnostics, prior.OrganizationID) {
		return
	}
	if err := r.change(ctx, &prior, &plan); err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	plan.identity(r.client)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *privateRecordResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m privateRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	// A zone may disappear before the scan or before the conditional write.
	if err := r.change(ctx, &m, nil); err != nil {
		if check := verifyZoneAbsent(ctx, r.client, m.ProjectID.ValueString(), m.ZoneID.ValueString(), err); check != nil {
			apiError(&resp.Diagnostics, check)
		}
	}
}
func (r *privateRecordResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	r.importKey(ctx, req, resp, "pzn_<ID>/name/TYPE", func(parts []string) bool {
		return scopedID(parts[0], "pzn") && validate.Problem(parts[1], false, true) == "" && privateType(parts[2]) && !(parts[1] == "@" && parts[2] == "CNAME")
	}, "zone_id", "name", "type")
}
