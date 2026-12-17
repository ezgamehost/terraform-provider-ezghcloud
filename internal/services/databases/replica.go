package databases

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type replicaFields struct {
	ID                    types.String `tfsdk:"id"`
	OrganizationID        types.String `tfsdk:"organization_id"`
	ProjectID             types.String `tfsdk:"project_id"`
	DatabaseID            types.String `tfsdk:"database_id"`
	Name                  types.String `tfsdk:"name"`
	Tags                  types.Map    `tfsdk:"tags"`
	ResourceName          types.String `tfsdk:"resource_name"`
	Region                types.String `tfsdk:"region"`
	Engine                types.String `tfsdk:"engine"`
	EngineVersion         types.String `tfsdk:"engine_version"`
	InstanceType          types.String `tfsdk:"instance_type"`
	Dedicated             types.Bool   `tfsdk:"dedicated"`
	MaxLagBytes           types.Int64  `tfsdk:"max_lag_bytes"`
	LagBytes              types.String `tfsdk:"lag_bytes"`
	LastReportedAt        types.String `tfsdk:"last_reported_at"`
	StorageSizeGiB        types.Int64  `tfsdk:"storage_size_gib"`
	StorageVolumeType     types.String `tfsdk:"storage_volume_type"`
	StorageIOPS           types.Int64  `tfsdk:"storage_iops"`
	StorageThroughputMBps types.Int64  `tfsdk:"storage_throughput_mbps"`
	EndpointHostname      types.String `tfsdk:"endpoint_hostname"`
	EndpointPort          types.Int64  `tfsdk:"endpoint_port"`
	Status                types.String `tfsdk:"status"`
	Reason                types.String `tfsdk:"reason"`
	CreatedAt             types.String `tfsdk:"created_at"`
	UpdatedAt             types.String `tfsdk:"updated_at"`
}
type replicaModel struct {
	replicaFields
	OperationID      types.String `tfsdk:"operation_id"`
	OperationTimeout types.String `tfsdk:"operation_timeout"`
}
type replicaResource struct{ client *client.Client }

func (*replicaResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_database_read_replica"
}
func (*replicaResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	computed := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: desc}
	}
	immutable := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: desc, PlanModifiers: keepString}
	}
	resp.Schema = schema.Schema{Description: "An asynchronous PostgreSQL read replica. If the replica fails, the next apply requests an in-place rebuild from its source. Destroying the replica leaves its source unchanged. Promotion is an explicit action outside Terraform. After promotion, remove the replica from configuration and import the new database separately.", Attributes: map[string]schema.Attribute{
		"id":                      immutable("Read replica ID (dbr_)."),
		"organization_id":         immutable("Organization managed by the configured provider."),
		"project_id":              schema.StringAttribute{Required: true, Description: "Project containing the source database. Immutable."},
		"database_id":             schema.StringAttribute{Required: true, Description: "Source PostgreSQL database ID (dbi_). Immutable."},
		"region":                  schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: keepString, Description: "Region of the replica. Defaults to the source region. Immutable."},
		"resource_name":           immutable("IAM resource name."),
		"name":                    schema.StringAttribute{Required: true, Description: "Replica name."},
		"tags":                    schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType, Default: mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{})), Description: "Resource tags."},
		"engine":                  immutable("Source engine."),
		"engine_version":          immutable("Source major version."),
		"instance_type":           schema.StringAttribute{Required: true, Description: "Compute size of this replica. Changes in place."},
		"dedicated":               schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false), Description: "Keep this replica out of the shared reader endpoint. Defaults to false."},
		"max_lag_bytes":           schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(16777216), Description: "Maximum replay lag in bytes for a healthy replica, 1 through 1073741824. Defaults to 16777216."},
		"lag_bytes":               computed("Last measured replay lag as a decimal byte count, null when unavailable."),
		"last_reported_at":        computed("Time of the most recent lag report."),
		"endpoint_hostname":       computed("Read-only hostname for this replica, null while unavailable."),
		"endpoint_port":           schema.Int64Attribute{Computed: true, Description: "Port for this replica, null while unavailable."},
		"storage_size_gib":        schema.Int64Attribute{Computed: true, Description: "Storage size in GiB."},
		"storage_volume_type":     computed("Storage volume type."),
		"storage_iops":            schema.Int64Attribute{Computed: true, Description: "Provisioned storage IOPS."},
		"storage_throughput_mbps": schema.Int64Attribute{Computed: true, Description: "Provisioned storage throughput in MB/s."},
		"status":                  computed("Replica availability and lifecycle status."),
		"reason":                  computed("Reason for the reported status, if any."),
		"created_at":              immutable("When the replica was created."),
		"updated_at":              computed("When the replica was last updated."),
		"operation_id":            computed("Last operation started through Terraform, unavailable on import."),
		"operation_timeout":       schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultTimeout), Description: "Maximum wait for a change, for example 60m."},
	}}
}
func (r *replicaResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}
func (r *replicaResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importProject(ctx, req, resp, r.client, "dbr_")
}
func (*replicaResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var m replicaModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.DatabaseID.ValueString()
	if known(m.DatabaseID) && (!strings.HasPrefix(id, "dbi_") || !prefixedID.MatchString(id)) {
		resp.Diagnostics.AddAttributeError(path.Root("database_id"), "Invalid database ID", "Use a source database ID starting with dbi_.")
	}
	if n := m.MaxLagBytes.ValueInt64(); known(m.MaxLagBytes) && (n < 1 || n > 1073741824) {
		resp.Diagnostics.AddAttributeError(path.Root("max_lag_bytes"), "Invalid replication lag", "Choose 1 through 1073741824 bytes.")
	}
	if req.State.Raw.IsNull() {
		return
	}
	var state replicaModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for k, pair := range map[string][2]types.String{"project_id": {m.ProjectID, state.ProjectID}, "database_id": {m.DatabaseID, state.DatabaseID}, "region": {m.Region, state.Region}} {
		if !pair[0].Equal(pair[1]) {
			resp.Diagnostics.AddAttributeError(path.Root(k), k+" can't change", "Create a separate read replica to change the source, project or region.")
		}
	}
	if state.Status.ValueString() == "failed" && !resp.Diagnostics.HasError() {
		// Refresh can discover a failure after create timed out. Request an
		// update under the same ID even if configuration has not changed.
		for _, key := range []string{"status", "reason", "operation_id", "updated_at", "lag_bytes", "last_reported_at", "endpoint_hostname", "storage_volume_type"} {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(key), types.StringUnknown())...)
		}
		for _, key := range []string{"endpoint_port", "storage_size_gib", "storage_iops", "storage_throughput_mbps"} {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(key), types.Int64Unknown())...)
		}
	}
}
func (f *replicaFields) read(ctx context.Context, c *client.Client) error {
	var v struct {
		Slug, ResourceName, Database, Region, Name, Engine, EngineVersion, InstanceType, MaxLagBytes, Status, CreatedAt, UpdatedAt string
		Tags                                                                                                                       map[string]string
		Dedicated                                                                                                                  bool
		LagBytes, LastReportedAt, Reason                                                                                           *string
		Endpoint                                                                                                                   *endpointView
		Storage                                                                                                                    struct {
			VolumeType                    string
			SizeGiB, IOPS, ThroughputMBps int64
		}
	}
	out, err := c.Do(ctx, service, "GET", client.ProjectPath(c.OrganizationID, f.ProjectID.ValueString(), "read-replicas", f.ID.ValueString()), nil)
	if err != nil {
		return err
	}
	if err = out.Decode(&v); err != nil {
		return err
	}
	if v.Slug != f.ID.ValueString() || !strings.HasPrefix(v.Slug, "dbr_") || !prefixedID.MatchString(v.Slug) {
		return fmt.Errorf("read replica response did not match requested identity")
	}
	maxLag, err := strconv.ParseInt(v.MaxLagBytes, 10, 64)
	if err != nil || maxLag < 1 || maxLag > 1073741824 {
		return fmt.Errorf("invalid read replica lag threshold")
	}
	f.OrganizationID = types.StringValue(c.OrganizationID)
	f.DatabaseID = types.StringValue(v.Database)
	f.ResourceName = types.StringValue(v.ResourceName)
	f.Name = types.StringValue(v.Name)
	f.Region = types.StringValue(v.Region)
	f.Engine = types.StringValue(v.Engine)
	f.EngineVersion = types.StringValue(v.EngineVersion)
	f.InstanceType = types.StringValue(v.InstanceType)
	f.Status = types.StringValue(v.Status)
	f.CreatedAt = types.StringValue(v.CreatedAt)
	f.UpdatedAt = types.StringValue(v.UpdatedAt)
	f.Tags = mapValue(ctx, v.Tags)
	f.Dedicated = types.BoolValue(v.Dedicated)
	f.MaxLagBytes = types.Int64Value(maxLag)
	f.LagBytes = types.StringPointerValue(v.LagBytes)
	f.Reason = types.StringPointerValue(v.Reason)
	f.LastReportedAt = types.StringPointerValue(v.LastReportedAt)
	f.EndpointHostname, f.EndpointPort = endpointFields(v.Endpoint)
	f.StorageSizeGiB = types.Int64Value(v.Storage.SizeGiB)
	f.StorageVolumeType = types.StringValue(v.Storage.VolumeType)
	f.StorageIOPS = types.Int64Value(v.Storage.IOPS)
	f.StorageThroughputMBps = types.Int64Value(v.Storage.ThroughputMBps)
	return nil
}

// body includes only changed fields on an update. The wire uses a decimal
// string even though the bounded configured limit fits a Terraform integer.
func (m *replicaModel) body(ctx context.Context, old *replicaModel, d *diag.Diagnostics) map[string]any {
	b := map[string]any{}
	if old == nil {
		b["database"] = m.DatabaseID.ValueString()
		setString(b, "region", m.Region)
	}
	if old == nil || !m.Name.Equal(old.Name) {
		b["name"] = m.Name.ValueString()
	}
	if old == nil || !m.InstanceType.Equal(old.InstanceType) {
		b["instanceType"] = m.InstanceType.ValueString()
	}
	if old == nil || !m.MaxLagBytes.Equal(old.MaxLagBytes) {
		b["maxLagBytes"] = strconv.FormatInt(m.MaxLagBytes.ValueInt64(), 10)
	}
	if old == nil || !m.Dedicated.Equal(old.Dedicated) {
		b["dedicated"] = m.Dedicated.ValueBool()
	}
	if old == nil || !m.Tags.Equal(old.Tags) {
		tags, diags := stringMap(ctx, m.Tags)
		d.Append(diags...)
		b["tags"] = tags
	}
	if len(b) == 0 && old != nil && old.Status.ValueString() == "failed" {
		// The API rebuilds a failed replica on any nonempty PATCH.
		b["name"] = m.Name.ValueString()
	}
	return b
}

func (r *replicaResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m replicaModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	r.change(ctx, &m, nil, &resp.State, &resp.Diagnostics)
}
func (r *replicaResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old replicaModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	r.change(ctx, &m, &old, &resp.State, &resp.Diagnostics)
}
func (r *replicaResource) change(ctx context.Context, m, old *replicaModel, state *tfsdk.State, d *diag.Diagnostics) {
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, d)
	defer cancel()
	body := m.body(ctx, old, d)
	if d.HasError() {
		return
	}
	method, p := "POST", client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "read-replicas")
	if old != nil {
		if len(body) == 0 {
			m.OperationID = old.OperationID
			r.refresh(ctx, m, state, d)
			return
		}
		method, p = "PATCH", client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "read-replicas", old.ID.ValueString())
	}
	out, err := r.client.Do(ctx, service, method, p, body)
	if err != nil {
		apiError(d, err)
		return
	}
	if old == nil {
		id, err := operationResourceID(out.Body)
		if err != nil || !strings.HasPrefix(id, "dbr_") {
			d.AddError("Missing read replica ID", "The create operation did not return a read replica ID.")
			return
		}
		m.ID = types.StringValue(id)
		m.OrganizationID = types.StringValue(r.client.OrganizationID)
		m.Status = types.StringValue("creating")
	} else {
		m.Status = types.StringValue("modifying")
	}
	m.OperationID = operationID(out)
	d.Append(setKnown(ctx, state, m)...)
	if d.HasError() {
		return
	}
	if err = waitResponse(ctx, r.client, out); err != nil {
		if old == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			d.AddWarning("Read replica still being created", fmt.Sprintf("Refresh to resume waiting for operation %s on %s.", m.OperationID.ValueString(), m.ID.ValueString()))
			return
		}
		apiError(d, fmt.Errorf("read replica %s, operation %s: %w", m.ID.ValueString(), m.OperationID.ValueString(), err))
		return
	}
	r.refresh(ctx, m, state, d)
}

func (r *replicaResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m replicaModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	if err := m.read(ctx, r.client); err != nil {
		if missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err); missing {
			resp.State.RemoveResource(ctx)
		} else {
			apiError(&resp.Diagnostics, e)
		}
		return
	}
	if !known(m.OperationID) {
		m.OperationID = types.StringValue("")
	}
	if !known(m.OperationTimeout) {
		m.OperationTimeout = types.StringValue(defaultTimeout)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Status.ValueString() != "creating" || m.OperationID.ValueString() == "" {
		return
	}
	waitCtx, cancel := timeoutContext(ctx, m.OperationTimeout, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Wait(waitCtx, service, client.OrgPath(r.client.OrganizationID, "operations", m.OperationID.ValueString())); err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	r.refresh(waitCtx, &m, &resp.State, &resp.Diagnostics)
}
func (r *replicaResource) refresh(ctx context.Context, m *replicaModel, state *tfsdk.State, d *diag.Diagnostics) {
	if err := m.read(ctx, r.client); err != nil {
		apiError(d, err)
		return
	}
	d.Append(state.Set(ctx, m)...)
}
func (r *replicaResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m replicaModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	p := client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "read-replicas", m.ID.ValueString())
	out, err := r.client.Do(ctx, service, "DELETE", p, nil)
	if deleteInProgress(err) {
		err = waitDeleting(ctx, r.client, service, p, err)
	}
	if err != nil {
		if missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err); !missing {
			apiError(&resp.Diagnostics, e)
		}
		return
	}
	if err = waitResponse(ctx, r.client, out); err != nil {
		apiError(&resp.Diagnostics, err)
	}
}
