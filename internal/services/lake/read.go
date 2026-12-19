package lake

import (
	"context"
	"errors"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func (b *identity) validate(c *client.Client, newResource bool) error {
	if c == nil {
		return errors.New("configure the EZGH Cloud provider before reading Lake resources")
	}
	if known(b.Org) && b.Org.ValueString() != c.OrganizationID {
		return errors.New("organization_id must match the configured provider organization")
	}
	if !validOrg(c.OrganizationID) || !validID(b.Project.ValueString(), "prj") {
		return errors.New("use the configured organization and a prefixed project ID (prj_) for Lake")
	}
	b.Org = types.StringValue(c.OrganizationID)
	if newResource {
		b.ID = types.StringNull()
	}
	return nil
}

func (k kind) check(c *client.Client, m model, create bool, d *diag.Diagnostics) bool {
	if d.HasError() {
		return false
	}
	b := m.base()
	if e := b.validate(c, create); e != nil {
		d.AddError("Invalid Lake scope", e.Error())
		return false
	}
	if !create && !validID(b.ID.ValueString(), k.prefix) {
		d.AddAttributeError(path.Root("id"), "Invalid Lake ID", "Use the canonical "+k.prefix+"_ identifier.")
		return false
	}
	return true
}

func getPolicy(ctx context.Context, c *client.Client, b *identity) (policy, string, error) {
	var p policy
	out, err := c.Do(ctx, service, "GET", b.item(c, tableKind, "maintenance"), nil)
	if err != nil {
		return p, "", err
	}
	if err = out.Decode(&p); err != nil {
		return p, "", err
	}
	if p.History < 24 || p.History > 720 || p.Target < 16 || p.Target > 128 {
		return p, "", errors.New("the Lake API returned invalid table maintenance settings")
	}
	return p, out.Header.Get("ETag"), nil
}

func fill(ctx context.Context, c *client.Client, m model, v *record, d *diag.Diagnostics) error {
	b := m.base()
	if conn, ok := m.(*connectionModel); ok && known(conn.ResourceID) && !conn.matches(v) {
		return errors.New("the pipeline connection identity changed, refusing to attach the existing private scope")
	}
	b.Name = types.StringValue(v.Name)
	b.Region = types.StringValue(v.Region)
	b.ResourceName = types.StringValue(v.ResourceName)
	b.Status = types.StringValue(v.Status)
	switch t := catalogModel(m).(type) {
	case *connectionModel:
		t.readConnection(v)
	case *pipelineModel:
		t.readPipeline(ctx, v, d)
	case *bucketModel:
		t.Mode = types.StringValue(v.StorageMode)
		t.BucketID = types.StringPointerValue(v.BucketID)
		t.BucketName = types.StringPointerValue(v.BucketName)
	case *namespaceModel:
		t.TableBucketID = types.StringValue(v.TableBucketID)
	case *tableModel:
		if p, ok := m.(*policyTableModel); ok {
			if err := p.readWriter(ctx, v, d); err != nil {
				return err
			}
		}
		t.Mode = types.StringValue(v.StorageMode)
		t.TableBucketID = types.StringValue(v.TableBucketID)
		t.NamespaceID = types.StringValue(v.NamespaceID)
		t.NamespaceName = types.StringValue(v.NamespaceName)
		t.TableUUID = types.StringPointerValue(v.TableUUID)
		t.SchemaID = types.Int64Value(v.SchemaID)
		t.Partition = types.StringNull()
		if day := v.day(); day != "" {
			t.Partition = types.StringValue(day)
		}
		cols := make([]columnModel, len(v.Columns))
		ids := make(map[string]int64, len(cols))
		for i, col := range v.Columns {
			cols[i] = columnModel{types.StringValue(col.Name), types.StringValue(col.Type), types.BoolValue(col.Required)}
			ids[col.Name] = col.FieldID
		}
		var ds diag.Diagnostics
		t.Columns, ds = types.ListValueFrom(ctx, columnType, cols)
		d.Append(ds...)
		t.FieldIDs, ds = types.MapValueFrom(ctx, types.Int64Type, ids)
		d.Append(ds...)
		p, _, err := getPolicy(ctx, c, b)
		if err != nil {
			return fmt.Errorf("read Lake table maintenance: %w", err)
		}
		t.History = types.Int64Value(p.History)
		t.Target = types.Int64Value(p.Target)
	}
	return nil
}

func (r *catalogResource) refresh(ctx context.Context, m model, s *tfsdk.State, d *diag.Diagnostics, allowMissing bool) {
	b := m.base()
	v, err := r.get(ctx, r.client, b, allowMissing)
	if err != nil {
		report(d, err)
		return
	}
	if v == nil {
		s.RemoveResource(ctx)
		return
	}
	// A previous apply may have timed out before publication. Wait for
	// the operation we started, then read its committed result.
	o := operation(m)
	if o != nil && known(o.OperationID) && b.Status.ValueString() == v.Status && (v.Status == "creating" || v.Status == "changing" || v.Status == "draining" || v.Status == "deleting") {
		loc := client.OrgPath(r.client.OrganizationID, "operations", o.OperationID.ValueString())
		if err = r.client.Wait(ctx, service, loc); err != nil {
			if !allowMissing || ctx.Err() != nil {
				report(d, fmt.Errorf("the Lake operation %s: %w", o.OperationID.ValueString(), err))
				return
			}
			// A previous operation can be expired or superseded. Check the
			// resource itself again instead of losing a still-live identity.
			d.AddWarning("Lake operation could not be confirmed", fmt.Sprintf("Reading the current resource after checking operation %s: %v", o.OperationID.ValueString(), err))
		}
		v, err = r.get(ctx, r.client, b, allowMissing)
		if err != nil {
			report(d, err)
			return
		}
		if v == nil {
			s.RemoveResource(ctx)
			return
		}
	}
	if !allowMissing && v.Status != "active" {
		d.AddError("Lake change not active", "Resource "+b.ID.ValueString()+" reports "+v.Status+". Refresh it before proceeding.")
		return
	}
	if err = fill(ctx, r.client, m, v, d); err != nil {
		report(d, err)
		return
	}
	if !d.HasError() {
		d.Append(s.Set(ctx, m)...)
	}
}

func (r *catalogResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	m := r.model(r.preview)
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, m)...)
	if !r.check(r.client, m, false, d) {
		return
	}
	ctx, cancel := bounded(ctx, m, d)
	defer cancel()
	if d.HasError() {
		return
	}
	line, ok := m.(*pipelineModel)
	managed := ok && (known(line.File) || known(line.Definition))
	if ok && !managed {
		// A drifted draft is still managed after a failed reconciliation.
		fence, ds := req.Private.GetKey(ctx, draftFence)
		d.Append(ds...)
		if d.HasError() {
			return
		}
		managed = len(fence) > 0
	}
	r.refresh(ctx, m, &resp.State, d, true)
	if managed && !d.HasError() && !resp.State.Raw.IsNull() {
		r.readDraftFence(ctx, line, resp)
	}
}

func (l *catalogLookup) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	m := l.model(l.preview)
	d := &resp.Diagnostics
	b := m.base()
	d.Append(req.Config.GetAttribute(ctx, path.Root("id"), &b.ID)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &b.Project)...)
	if !l.check(l.client, m, false, d) {
		return
	}
	v, err := l.get(ctx, l.client, b, false)
	if err != nil {
		report(d, err)
		return
	}
	if err = fill(ctx, l.client, m, v, d); err != nil {
		report(d, err)
		return
	}
	if d.HasError() {
		return
	}
	switch t := m.(type) {
	case *connectionModel:
		d.Append(resp.State.Set(ctx, t.connectionFields)...)
	case *pipelineModel:
		d.Append(resp.State.Set(ctx, t.pipelineFields)...)
	case *policyTableModel:
		d.Append(resp.State.Set(ctx, policyTableLookup{tableLookup{t.tableFields, types.StringPointerValue(v.SnapshotID), types.Int64Value(v.MetadataRevision)}, t.writerFields})...)
	case *tableModel:
		d.Append(resp.State.Set(ctx, tableLookup{t.tableFields, types.StringPointerValue(v.SnapshotID), types.Int64Value(v.MetadataRevision)})...)
	case *bucketModel:
		d.Append(resp.State.Set(ctx, t.bucketFields)...)
	case *namespaceModel:
		d.Append(resp.State.Set(ctx, t)...)
	}
}
