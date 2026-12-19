package lake

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	FieldID  int64  `json:"fieldId,omitempty"`
}
type transform struct {
	Column    string `json:"column"`
	Transform string `json:"transform"`
}
type tableSchema struct {
	Columns     []column    `json:"columns"`
	PartitionBy []transform `json:"partitionBy"`
	SchemaID    int64       `json:"schemaId"`
}

type policy struct {
	History int64 `json:"historyHours"`
	Target  int64 `json:"targetFileSizeMiB"`
}

type record struct {
	Slug, CreatedAt, UpdatedAt                                        string
	ID, OrganizationID, ProjectID, Name, Region, ResourceName, Status string
	StorageMode, NamespaceID, NamespaceName, TableBucketID            string
	BucketID, BucketName, TableUUID, SnapshotID                       *string
	MetadataRevision                                                  int64
	WritePolicy                                                       *writePolicy
	WriterPipelineID                                                  *string
	WriterStatus                                                      string
	WriterGeneration                                                  int64
	tableSchema
	connectionView
	pipelineView
	BlockingCode *string
}

func (b identity) item(c *client.Client, k kind, parts ...string) string {
	return client.ProjectPath(c.OrganizationID, b.Project.ValueString(), k.collection, append([]string{b.ID.ValueString()}, parts...)...)
}

func (k kind) validate(v *record, b *identity) error {
	if !validID(v.ID, k.prefix) || v.ID != b.ID.ValueString() || !validID(v.OrganizationID, "org") || !validID(v.ProjectID, "prj") ||
		(b.Org.ValueString() != v.OrganizationID && !uuidPattern.MatchString(b.Org.ValueString())) || b.Project.ValueString() != v.ProjectID ||
		v.ResourceName != "ezgh:"+v.Region+":"+v.OrganizationID+":"+v.ProjectID+":"+v.ID || v.Region == "" || v.Status == "" {
		return errors.New("the Lake API returned an incomplete or mismatched resource identity")
	}
	if k == connectionKind || k == pipelineKind {
		if v.Slug != v.ID || v.CreatedAt == "" || v.UpdatedAt == "" || !pipelineName.MatchString(v.Name) {
			return errors.New("the Lake API returned invalid pipeline metadata")
		}
		if k == pipelineKind {
			return v.validatePipeline()
		}
		return v.validateConnection()
	}
	if !namePattern.MatchString(v.Name) {
		return errors.New("the Lake API returned an invalid catalog name")
	}
	if k != namespaceKind && v.StorageMode != "managed" && v.StorageMode != "customer" {
		return errors.New("the Lake API returned an unknown storage mode")
	}
	if k != bucketKind && !validID(v.TableBucketID, "tbk") {
		return errors.New("the Lake API omitted the parent table bucket")
	}
	if k == bucketKind {
		if v.StorageMode == "customer" && (v.BucketID == nil || !validID(*v.BucketID, "bkt")) || v.StorageMode == "managed" && v.BucketID != nil {
			return errors.New("the Lake API returned an inconsistent storage attachment")
		}
	}
	if k == tableKind {
		if !validID(v.NamespaceID, "lns") || !namePattern.MatchString(v.NamespaceName) {
			return errors.New("the Lake API omitted the parent namespace")
		}
		if len(v.PartitionBy) > 1 || len(v.PartitionBy) == 1 && (v.PartitionBy[0].Transform != "day" || v.PartitionBy[0].Column == "") {
			return errors.New("the Lake API returned an unsupported partition transform")
		}
		if err := validColumns(v.Columns, v.day()); err != nil {
			return fmt.Errorf("invalid Lake schema: %w", err)
		}
		for i, col := range v.Columns {
			if col.FieldID != int64(i+1) {
				return errors.New("the Lake API returned missing or inconsistent field IDs")
			}
		}
	}
	return nil
}
func (v *record) day() string {
	if len(v.PartitionBy) == 0 {
		return ""
	}
	return v.PartitionBy[0].Column
}

// Confirm an exact resource 404 separately from authorization hiding or a
// missing parent. A failed project or collection read keeps the prior state.
func (k kind) confirmAbsence(ctx context.Context, c *client.Client, b *identity, err error) error {
	var api *client.Error
	if !errors.As(err, &api) || api.StatusCode != 404 || api.Code != "not_found" {
		return err
	}
	project := client.OrgPath(c.OrganizationID, "projects", b.Project.ValueString())
	out, e := c.Do(ctx, "orgs", "GET", project, nil)
	if e != nil {
		return fmt.Errorf("cannot confirm Lake resource absence because the project is inaccessible: %w", e)
	}
	var parent struct{ ID, Slug string }
	if out.Decode(&parent) != nil || (b.Project.ValueString() != parent.ID && b.Project.ValueString() != parent.Slug) {
		return errors.New("cannot confirm Lake resource absence because the project identity is missing")
	}
	items, e := c.List(ctx, service, project+"/"+k.collection)
	if e != nil {
		return fmt.Errorf("cannot confirm Lake resource absence from the project catalog: %w", e)
	}
	for _, row := range items {
		id, _ := row["id"].(string)
		if !validID(id, k.prefix) || id == b.ID.ValueString() {
			return errors.New("the Lake item and project catalog disagree, refresh before retrying")
		}
	}
	return nil
}

// Only the exact primary resource GET may signal absence. A missing policy,
// operation, or schema response must never forget the resource.
func (k kind) get(ctx context.Context, c *client.Client, b *identity, confirm bool) (*record, error) {
	out, err := c.Do(ctx, service, "GET", b.item(c, k), nil)
	if err != nil {
		if confirm {
			err = k.confirmAbsence(ctx, c, b, err)
		}
		return nil, err
	}
	var v record
	if err = out.Decode(&v); err != nil {
		return nil, err
	}
	if err = k.validate(&v, b); err != nil {
		return nil, err
	}
	return &v, nil
}

// The shared client retries POST with the same generated key. Send a key
// on PUT and DELETE as well, but refresh after an ambiguous result instead
// of automatically resending a document replacement or deletion.
func mutate(ctx context.Context, c *client.Client, method, p string, body any, etag string) (*client.Response, error) {
	h := http.Header{}
	if method != "POST" {
		h.Set("Idempotency-Key", rand.Text())
	}
	if method == "PUT" {
		if len(etag) < 3 || etag[0] != '"' || etag[len(etag)-1] != '"' {
			return nil, errors.New("the Lake API omitted a strong ETag, refusing to overwrite a document")
		}
		h.Set("If-Match", etag)
	}
	return c.DoWithHeaders(ctx, service, method, p, body, h)
}

type accepted struct {
	ID, OrganizationID, ProjectID, Type string
	Target                              struct{ ResourceName string }
}

func (a accepted) target(k kind, b *identity, event string) (string, error) {
	parts := strings.Split(a.Target.ResourceName, ":")
	if a.Type != event || !uuidPattern.MatchString(a.ID) || !uuidPattern.MatchString(a.OrganizationID) || !uuidPattern.MatchString(a.ProjectID) ||
		len(parts) != 5 || parts[0] != "ezgh" || !validID(parts[2], "org") || !validID(parts[3], "prj") || !validID(parts[4], k.prefix) ||
		(b.Org.ValueString() != parts[2] && !strings.EqualFold(b.Org.ValueString(), a.OrganizationID)) ||
		b.Project.ValueString() != parts[3] ||
		known(b.ID) && b.ID.ValueString() != parts[4] {
		return "", errors.New("the Lake API returned an unexpected operation identity or target")
	}
	return parts[4], nil
}

// Save the assigned ID as soon as an operation is accepted. Unknown plan
// outputs are still null at this point, including the new Iceberg UUID.
func savePending(ctx context.Context, s *tfsdk.State, m model, d *diag.Diagnostics) bool {
	d.Append(s.Set(ctx, m)...)
	if d.HasError() {
		return false
	}
	raw, err := tftypes.Transform(s.Raw, func(_ *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if !v.IsKnown() {
			return tftypes.NewValue(v.Type(), nil), nil
		}
		return v, nil
	})
	if err != nil {
		d.AddError("Cannot retain Lake identity", err.Error())
		return false
	}
	s.Raw = raw
	return true
}

func (r *catalogResource) await(ctx context.Context, out *client.Response, event string, m model, s *tfsdk.State, d *diag.Diagnostics) error {
	var a accepted
	if out.StatusCode != 202 || out.Decode(&a) != nil {
		return errors.New("the Lake API did not return the expected operation")
	}
	b := m.base()
	id, err := a.target(r.kind, b, event)
	if err != nil {
		return err
	}
	switch event {
	case "CreateTable", "CreateTableBucket", "CreatePipelineConnection":
		b.ID = types.StringValue(id)
		b.Status = types.StringValue("creating")
	case "ActivatePipeline":
		b.Status = types.StringValue("activating")
	case "UpdateTableSchema", "RenewPipelineConnection":
		b.Status = types.StringValue("changing")
	case "DeleteTableBucket", "DeletePipelineConnection", "DeletePipeline":
		b.Status = types.StringValue("deleting")
	case "DeleteTable", "DetachTable":
		b.Status = types.StringValue("draining")
	}
	operation(m).OperationID = types.StringValue(a.ID)
	if !savePending(ctx, s, m, d) {
		return fmt.Errorf("the Lake API accepted operation %s for %s, recover the resource using import", a.ID, id)
	}
	// Lake emits path-absolute Location headers using UUIDs. Refuse an
	// unrelated operation even if it would be safe to contact its origin.
	loc := client.OrgPath(a.OrganizationID, "operations", a.ID)
	if out.Header.Get("Location") != loc {
		return fmt.Errorf("the Lake operation %s for %s returned an unexpected Location", a.ID, id)
	}
	if seconds, e := strconv.ParseInt(out.Header.Get("Retry-After"), 10, 32); e == nil && seconds > 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("operation %s on %s: %w", a.ID, id, ctx.Err())
		case <-time.After(time.Duration(seconds) * time.Second):
		}
	}
	if err = r.client.Wait(ctx, service, loc); err != nil {
		return fmt.Errorf("operation %s on %s: %w", a.ID, id, err)
	}
	return nil
}

func report(d *diag.Diagnostics, err error) {
	if err == nil {
		return
	}
	detail := err.Error()
	var api *client.Error
	if errors.As(err, &api) {
		switch api.Code {
		case "precondition_failed", "resource_busy", "operation_in_progress":
			detail += ". Refresh the resource and create a new plan."
		case "resource_not_empty":
			detail += ". Remove contained resources first."
		case "name_in_use":
			detail += ". Import the existing resource or choose another name."
		case "storage_blocked":
			detail += ". Check the Object Storage bucket and its Lake grant."
		}
	}
	d.AddError("Lake request failed", detail)
}
