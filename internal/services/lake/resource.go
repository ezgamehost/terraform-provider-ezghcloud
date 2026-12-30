package lake

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func bounded(ctx context.Context, m model, d *diag.Diagnostics) (context.Context, context.CancelFunc) {
	duration, err := timeout(m)
	if err != nil {
		d.AddAttributeError(path.Root("operation_timeout"), "Invalid operation timeout", err.Error())
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, duration)
}

func createBody(ctx context.Context, m model, d *diag.Diagnostics) map[string]any {
	body := map[string]any{"name": m.base().Name.ValueString()}
	switch v := m.(type) {
	case *connectionModel:
		return v.create(ctx, d)
	case *bucketModel:
		body["region"], body["storageMode"], body["bucketId"] = v.Region.ValueString(), v.Mode.ValueString(), v.BucketID.ValueStringPointer()
	case *namespaceModel:
		body["tableBucketId"] = v.TableBucketID.ValueString()
	case *tableModel:
		if known(v.FormatVersion) {
			if !validFormatVersion(v.FormatVersion.ValueInt64()) {
				d.AddAttributeError(path.Root("format_version"), "Invalid Lake configuration", "Choose Iceberg format version 2 or 3.")
				return nil
			}
			body["formatVersion"] = v.FormatVersion.ValueInt64()
		}
		cols, ok := columns(ctx, v.Columns, d)
		if !ok {
			d.AddError("Unknown Lake columns", "The complete schema must be known when creating a table.")
			return nil
		}
		if known(v.WritePolicy) {
			p, ready := v.policy(ctx, cols, d)
			if !ready {
				if !d.HasError() {
					d.AddError("Unknown Lake write policy", "The complete write policy must be known when creating a table.")
				}
				return nil
			}
			body["writePolicy"] = p
		}
		parts, ready := v.partitions(d)
		if !ready {
			if !d.HasError() {
				d.AddError("Unknown Lake partition", "The partition specification must be known when creating a table.")
			}
			return nil
		}
		if err := validateColumns(cols, parts, false); err != nil {
			d.AddAttributeError(path.Root("columns"), "Invalid Lake schema", err.Error())
			return nil
		}
		if err := checkPartitionName(cols, parts); err != nil {
			d.AddAttributeError(path.Root("columns"), "Invalid Lake schema", err.Error())
			return nil
		}
		body["namespaceId"], body["columns"], body["partitionBy"] = v.NamespaceID.ValueString(), cols, parts
	}
	return body
}

func (r *catalogResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	m := r.model()
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, m)...)
	if !r.check(r.client, m, true, d) {
		return
	}
	ctx, cancel := bounded(ctx, m, d)
	defer cancel()
	if t, ok := m.(*pipelineModel); ok {
		if !d.HasError() {
			r.createDraft(ctx, t, resp)
		}
		return
	}
	body := createBody(ctx, m, d)
	if d.HasError() {
		return
	}
	b := m.base()
	p := client.ProjectPath(r.client.OrganizationID, b.Project.ValueString(), r.collection)
	out, err := mutate(ctx, r.client, "POST", p, body, "")
	if err != nil {
		report(d, err)
		return
	}
	if r.kind == namespaceKind {
		var v record
		if out.StatusCode != 201 || out.Decode(&v) != nil {
			report(d, errors.New("the Lake API omitted the new namespace"))
			return
		}
		if !validID(v.ID, r.prefix) {
			report(d, errors.New("the Lake API omitted the namespace ID"))
			return
		}
		b.ID = types.StringValue(v.ID)
		if !savePending(ctx, &resp.State, m, d) {
			return
		}
		if err = r.validate(&v, b); err != nil {
			report(d, err)
			return
		}
		if err = fill(ctx, r.client, m, &v, d); err != nil {
			report(d, err)
			return
		}
		d.Append(resp.State.Set(ctx, m)...)
		return
	}
	event := "CreateTableBucket"
	if r.kind == connectionKind {
		event = "CreatePipelineConnection"
	}
	if r.kind == tableKind {
		event = "CreateTable"
	}
	if err = r.await(ctx, out, event, m, &resp.State, d); err != nil {
		report(d, err)
		return
	}
	r.finishCreate(ctx, m, &resp.State, d)
}

// A completed create owns real data. Reporting a secondary failure as a
// create error taints that object, so the next apply could destroy it.
// Keep the accepted identity and use the next normal refresh to reconcile.
func (r *catalogResource) finishCreate(ctx context.Context, m model, state *tfsdk.State, d *diag.Diagnostics) {
	b := m.base()
	b.Status = types.StringValue("active")
	var history, target, format types.Int64
	table, isTable := m.(*tableModel)
	if isTable {
		history, target, format = table.History, table.Target, table.FormatVersion
		if err := r.maintenance(ctx, table, nil); err != nil {
			d.AddWarning("Lake table created, maintenance unconfirmed", fmt.Sprintf("Table %s was created. Run a new plan with refresh to reconcile maintenance in place. %v", b.ID.ValueString(), err))
		}
	}
	v, err := r.get(ctx, r.client, b, false)
	if err == nil {
		err = fill(ctx, r.client, m, v, d)
		if v.Status != "active" {
			d.AddWarning("Lake resource changed after creation", fmt.Sprintf("Resource %s now reports %s. Refresh before making more changes.", b.ID.ValueString(), v.Status))
		}
	}
	if err != nil {
		d.AddWarning("Lake resource created, refresh incomplete", fmt.Sprintf("Resource %s was created. Run a new plan with refresh before proceeding. %v", b.ID.ValueString(), err))
	}
	if isTable {
		// Terraform requires every configured value to match its plan, even
		// on partial success. Read always fetches the actual policy again.
		if known(history) {
			table.History = history
		}
		if known(target) {
			table.Target = target
		}
		table.reconcileFormat(format, d)
	}
	savePending(ctx, state, m, d)
}

// A concurrent Iceberg upgrade can land after the last live check. After
// a successful write Terraform requires the known plan value. The next
// ordinary Read always records the actual version.
func (t *tableModel) reconcileFormat(planned types.Int64, d *diag.Diagnostics) {
	if known(planned) && !planned.Equal(t.FormatVersion) {
		d.AddWarning("Lake table format changed during apply", fmt.Sprintf("Table %s reports v%d. Refresh and reconcile format_version before proceeding.", t.ID.ValueString(), t.FormatVersion.ValueInt64()))
		t.FormatVersion = planned
	}
}

func (r *catalogResource) maintenance(ctx context.Context, desired, prior *tableModel) error {
	// Omitted fields keep their existing value. Never overwrite a concurrent
	// policy edit between the plan and apply, even with a newly fetched ETag.
	manageHistory := known(desired.History) && (prior == nil || !desired.History.Equal(prior.History))
	manageTarget := known(desired.Target) && (prior == nil || !desired.Target.Equal(prior.Target))
	if !manageHistory && !manageTarget {
		return nil
	}
	current, etag, err := getPolicy(ctx, r.client, desired.base())
	if err != nil {
		return err
	}
	next := current
	if manageHistory {
		next.History = desired.History.ValueInt64()
	}
	if manageTarget {
		next.Target = desired.Target.ValueInt64()
	}
	if next == current {
		return nil
	}
	if prior != nil && (prior.History.ValueInt64() != current.History || prior.Target.ValueInt64() != current.Target) {
		return errors.New("the Lake maintenance changed after planning, refresh and create a new plan")
	}
	out, err := mutate(ctx, r.client, "PUT", desired.item(r.client, tableKind, "maintenance"), next, etag)
	if err != nil {
		return err
	}
	var saved policy
	if out.StatusCode != 200 || out.Decode(&saved) != nil || saved != next {
		return errors.New("the Lake API did not confirm the new maintenance settings")
	}
	return nil
}

func (r *catalogResource) schema(ctx context.Context, desired *tableModel, previous model, state *tfsdk.State, d *diag.Diagnostics) error {
	prior := previous.(*tableModel)
	if desired.Columns.Equal(prior.Columns) {
		return nil
	}
	next, ok := columns(ctx, desired.Columns, d)
	old, wasKnown := columns(ctx, prior.Columns, d)
	if !ok || !wasKnown {
		return errors.New("cannot update an unknown Lake schema")
	}
	if err := compatible(old, next); err != nil {
		return err
	}
	p := prior.item(r.client, tableKind, "schema")
	out, err := r.client.Do(ctx, service, "GET", p, nil)
	if err != nil {
		return err
	}
	var current tableSchema
	if err = out.Decode(&current); err != nil {
		return err
	}
	if len(current.Columns) != len(old) || compatible(old, current.Columns) != nil || current.SchemaID != prior.SchemaID.ValueInt64() {
		return errors.New("the Lake schema changed after planning, refresh and create a new plan")
	}
	if err := validateColumns(current.Columns, current.PartitionBy, true); err != nil {
		return fmt.Errorf("refresh the Lake schema and create a new plan: %w", err)
	}
	if err := checkPartitionName(next[len(old):], current.PartitionBy); err != nil {
		return err
	}
	for i, c := range current.Columns {
		next[i].FieldID = c.FieldID
	}
	out, err = mutate(ctx, r.client, "PUT", p, map[string]any{"columns": next}, out.Header.Get("ETag"))
	if err != nil {
		return err
	}
	if err = r.await(ctx, out, "UpdateTableSchema", previous, state, d); err != nil {
		return err
	}
	desired.OperationID = prior.OperationID
	return nil
}

func (r *catalogResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	plan, prior := r.model(), r.model()
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, plan)...)
	d.Append(req.State.Get(ctx, prior)...)
	if !r.check(r.client, prior, false, d) {
		return
	}
	ctx, cancel := bounded(ctx, plan, d)
	defer cancel()
	if d.HasError() {
		return
	}
	plan.base().ID = prior.base().ID
	plan.base().Org = prior.base().Org
	if r.kind == pipelineKind {
		r.updateDraft(ctx, plan.(*pipelineModel), prior.(*pipelineModel), req, resp)
		return
	}
	if r.kind == connectionKind {
		r.updateConnection(ctx, plan.(*connectionModel), prior.(*connectionModel), &resp.State, d)
		return
	}
	// A local operation_timeout change
	// should not start an operation, including on a blocked table bucket.
	if o := operation(plan); o != nil {
		o.OperationID = operation(prior).OperationID
		operation(prior).Timeout = o.Timeout
	}
	if r.kind != tableKind {
		d.Append(resp.State.Set(ctx, prior)...)
		return
	}
	table, old := plan.(*tableModel), prior.(*tableModel)
	checkFormatChange(table, old, d)
	checkWriter(table, old, false, d)
	if d.HasError() {
		return
	}
	if table.Columns.Equal(old.Columns) && table.History.Equal(old.History) && table.Target.Equal(old.Target) {
		d.Append(resp.State.Set(ctx, prior)...)
		return
	}
	if known(old.FormatVersion) {
		live, err := r.get(ctx, r.client, old.base(), false)
		if err != nil {
			report(d, err)
			return
		}
		if old.FormatVersion.ValueInt64() != live.tableFormat() {
			report(d, errors.New("the Iceberg format changed after planning, refresh and review the table before updating it"))
			return
		}
	}
	if err := r.schema(ctx, table, prior, &resp.State, d); err != nil {
		report(d, err)
		return
	}
	if err := r.maintenance(ctx, table, old); err != nil {
		// The schema operation may already have committed. Preserve its
		// result even when the separate maintenance request failed.
		r.refresh(ctx, plan, &resp.State, d, false)
		report(d, err)
		return
	}
	r.refresh(ctx, plan, &resp.State, d, false)
}

func (r *catalogResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	m := r.model()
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
	b := m.base()
	v, err := r.get(ctx, r.client, b, true)
	if err != nil {
		report(d, err)
		return
	}
	if v == nil {
		return
	}
	method, p, event := "DELETE", b.item(r.client, r.kind), "DeleteTableBucket"
	var body any
	if t, ok := m.(*pipelineModel); ok {
		if !t.matchesDraft(v) || !t.ActiveVersion.Equal(types.Int64PointerValue(v.ActiveVersion)) {
			report(d, errors.New("the pipeline changed after planning, refresh and review its active version before deletion"))
			return
		}
		r.checkedDraft(ctx, t, req.Private, false, d)
		if d.HasError() {
			return
		}
		event = "DeletePipeline"
	}
	if t, ok := m.(*connectionModel); ok {
		if !t.sameGrant(v) || v.SubscriptionCount == nil || *v.SubscriptionCount != 0 {
			report(d, errors.New("the pipeline connection changed or is still bound, refresh and remove its subscriptions before deleting it"))
			return
		}
		event = "DeletePipelineConnection"
	}
	if t, ok := m.(*tableModel); ok {
		if known(t.FormatVersion) && t.FormatVersion.ValueInt64() != v.tableFormat() {
			report(d, errors.New("the Iceberg format changed after planning, refresh and review the table before deletion"))
			return
		}
		if !v.writerReleased() {
			report(d, errors.New("cannot confirm that the table is free of pipeline writers, remove any binding explicitly before destroying the table"))
			return
		}
		// Lake increments the generation exactly once when a writer releases
		// the table. Allow removal of the planned writer, but never a second
		// claim and release that leaves the table looking free again.
		if known(t.WriterGeneration) {
			want := t.WriterGeneration.ValueInt64()
			if known(t.WriterPipelineID) {
				want++
			}
			if want != v.WriterGeneration {
				report(d, errors.New("the table writer generation changed after planning, refresh and review its outputs before deletion"))
				return
			}
		}
		if known(t.Mode) && t.Mode.ValueString() != v.StorageMode {
			report(d, errors.New("the Lake storage mode changed, refresh before destroying the table"))
			return
		}
		event = "DeleteTable"
		if v.StorageMode == "customer" {
			method, p, event, body = "POST", p+"/detach", "DetachTable", struct{}{}
		}
	}
	// A table bucket is always deleted *empty*. A whole-catalog detach
	// would also detach tables that Terraform has never managed.
	out, err := mutate(ctx, r.client, method, p, body, "")
	if err != nil {
		report(d, err)
		return
	}
	if r.kind == namespaceKind {
		if out.StatusCode != 204 {
			report(d, errors.New("the Lake API did not confirm namespace deletion"))
		}
		return
	}
	report(d, r.await(ctx, out, event, m, &resp.State, d))
}

func (r *catalogResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	p := strings.Split(req.ID, "/")
	if len(p) != 3 || !validOrg(p[0]) || !validID(p[1], "prj") || !validID(p[2], r.prefix) {
		resp.Diagnostics.AddError("Invalid import identifier", "Use organization_id/prj_<12-character ID>/"+r.prefix+"_<12-character ID>.")
		return
	}
	if r.client != nil && p[0] != r.client.OrganizationID {
		resp.Diagnostics.AddError("Organization mismatch", "The import organization must match the configured provider.")
		return
	}
	for i, key := range []string{"organization_id", "project_id", "id"} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(key), p[i])...)
	}
	if r.kind == connectionKind {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("renewal_generation"), types.Int64Value(0))...)
	}
	if r.kind != namespaceKind {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("operation_timeout"), types.StringValue(defaultTimeout))...)
	}
}
