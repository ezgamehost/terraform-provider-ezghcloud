package warehouse

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// This is the entire rotate request. A profile never accepts raw credentials.
type profileCredential struct {
	SecretID      string `json:"secretId"`
	SecretVersion int64  `json:"secretVersion"`
	SecretField   string `json:"secretField"`
}

func (m *profileModel) credential() profileCredential {
	return profileCredential{m.SecretID.ValueString(), m.SecretVersion.ValueInt64(), m.SecretField.ValueString()}
}

type profileConnection struct {
	Name   string   `json:"name" tfsdk:"name"`
	Tables []string `json:"tables" tfsdk:"tables"`
}
type profileObject struct {
	Database string `json:"database" tfsdk:"database"`
	Table    string `json:"table" tfsdk:"table"`
}
type profileInput struct {
	profileCredential
	Name            string              `json:"name"`
	User            string              `json:"user"`
	Connections     []profileConnection `json:"connections"`
	Objects         []profileObject     `json:"objects"`
	TransferConsent *bool               `json:"transferConsent"`
	StagingEnabled  *bool               `json:"stagingEnabled"`
}

func validProfileConnections(list []profileConnection) bool {
	seen := map[string]bool{}
	for _, conn := range list {
		if seen[conn.Name] || !profileName(conn.Name) || len(conn.Tables) == 0 || len(conn.Tables) > 32 {
			return false
		}
		seen[conn.Name] = true
		tables := map[string]bool{}
		for _, table := range conn.Tables {
			if !profileTable(table) || tables[table] {
				return false
			}
			tables[table] = true
		}
	}
	return list != nil && len(list) <= 32
}

func validProfileObjects(list []profileObject) bool {
	seen := map[profileObject]bool{}
	for _, obj := range list {
		if seen[obj] || !profileTable(obj.Database) || !profileTable(obj.Table) || obj.Database == "system" || obj.Database == "information_schema" {
			return false
		}
		seen[obj] = true
	}
	return list != nil && len(list) <= 32
}

type profileView struct {
	profileInput
	ID, Slug, ResourceName, OrganizationID, ProjectID, Region, WarehouseID string
	Revision                                                               int64
	Status, CreatedAt, UpdatedAt                                           string
	Failure                                                                *struct{ Code string }
}

func (m *profileMetadata) check(c *client.Client, create bool, d *diag.Diagnostics) bool {
	if d.HasError() || !validateOrg(m.Org, c, d) {
		return false
	}
	if !profileOrg(c.OrganizationID) || !hasPrefixID(m.Project.ValueString(), "prj") || !hasPrefixID(m.Warehouse.ValueString(), "whs") ||
		!create && !hasPrefixID(m.ID.ValueString(), "wep") {
		d.AddError("Invalid execution profile identity", "Use the configured organization and prefixed project, warehouse and execution profile IDs.")
		return false
	}
	m.Org = types.StringValue(c.OrganizationID)
	return true
}
func (m *profileMetadata) route(parts ...string) string {
	return client.ProjectPath(m.Org.ValueString(), m.Project.ValueString(), "warehouses", append([]string{m.Warehouse.ValueString(), "execution-profiles"}, parts...)...)
}

// The operation and the profile carry UUIDs. Resource names carry slugs.
// Validate both before attaching either identity to state.
func (m *profileMetadata) target(org, project, id, name string) (string, error) {
	parts := strings.Split(name, ":")
	if !profileUUID.MatchString(org) || !profileUUID.MatchString(project) || !profileUUID.MatchString(id) ||
		len(parts) != 5 || parts[0] != "ezgh" || parts[1] == "" || !hasPrefixID(parts[2], "org") || parts[3] != m.Project.ValueString() || !hasPrefixID(parts[4], "wep") ||
		(m.Org.ValueString() != parts[2] && !strings.EqualFold(m.Org.ValueString(), org)) ||
		known(m.ID) && m.ID.ValueString() != parts[4] || known(m.UUID) && m.UUID.ValueString() != id ||
		known(m.ResourceName) && m.ResourceName.ValueString() != name {
		return "", errors.New("Warehouse returned an unexpected execution profile identity or target")
	}
	return parts[4], nil
}

func (m *profileMetadata) get(ctx context.Context, c *client.Client, confirm bool) (*profileView, error) {
	out, err := c.Do(ctx, service, "GET", m.route(m.ID.ValueString()), nil)
	if err != nil {
		var api *client.Error
		if confirm && errors.As(err, &api) && api.StatusCode == 404 && api.Code == "not_found" {
			return nil, m.confirmAbsence(ctx, c)
		}
		return nil, err
	}
	var v profileView
	if out.StatusCode != 200 || out.Decode(&v) != nil {
		return nil, errors.New("Warehouse returned an invalid execution profile response")
	}
	slug, err := m.target(v.OrganizationID, v.ProjectID, v.ID, v.ResourceName)
	if err != nil {
		return nil, err
	}
	if v.Slug != slug || v.WarehouseID != m.Warehouse.ValueString() || v.Region == "" || !strings.HasPrefix(v.ResourceName, "ezgh:"+v.Region+":") ||
		v.Revision < 1 || v.Status == "" || v.CreatedAt == "" || v.UpdatedAt == "" || !profileName(v.Name) || !profileName(v.User) ||
		!hasPrefixID(v.SecretID, "sec") || v.SecretVersion < 1 || v.SecretVersion > 2147483647 || !profileField.MatchString(v.SecretField) ||
		!validProfileConnections(v.Connections) || !validProfileObjects(v.Objects) ||
		v.TransferConsent == nil || v.StagingEnabled == nil || *v.StagingEnabled && !*v.TransferConsent {
		return nil, errors.New("Warehouse returned incomplete or mismatched execution profile metadata")
	}
	return &v, nil
}

// The admission gate also returns 404. Do not forget a profile (and try
// to recreate its grant) on a hidden warehouse or a disabled collection.
func (m *profileMetadata) confirmAbsence(ctx context.Context, c *client.Client) error {
	parent, err := readWarehouse(ctx, c, m.Project.ValueString(), m.Warehouse.ValueString())
	if err != nil || parent.Slug != m.Warehouse.ValueString() {
		return errors.New("cannot confirm profile absence because the warehouse is inaccessible")
	}
	list, err := c.List(ctx, service, m.route())
	if err != nil {
		return fmt.Errorf("cannot confirm profile absence in this warehouse: %w", err)
	}
	for _, row := range list {
		slug, _ := row["slug"].(string)
		if !hasPrefixID(slug, "wep") || slug == m.ID.ValueString() || row["warehouseId"] != m.Warehouse.ValueString() {
			return errors.New("cannot confirm profile absence because the profile list disagrees with the individual lookup")
		}
	}
	return nil
}

func (m *profileMetadata) fill(v *profileView) {
	m.ID, m.UUID = types.StringValue(v.Slug), types.StringValue(v.ID)
	m.ResourceName, m.Region = types.StringValue(v.ResourceName), types.StringValue(v.Region)
	m.Name, m.Status = types.StringValue(v.Name), types.StringValue(v.Status)
	m.Consent, m.Staging = types.BoolPointerValue(v.TransferConsent), types.BoolPointerValue(v.StagingEnabled)
	m.Revision = types.Int64Value(v.Revision)
	m.FailureCode = types.StringNull()
	if v.Failure != nil {
		m.FailureCode = types.StringValue(v.Failure.Code)
	}
	m.CreatedAt, m.UpdatedAt = types.StringValue(v.CreatedAt), types.StringValue(v.UpdatedAt)
}

func (m *profileModel) load(ctx context.Context, v *profileView, d *diag.Diagnostics) {
	m.fill(v)
	m.User = types.StringValue(v.User)
	m.SecretID, m.SecretVersion, m.SecretField = types.StringValue(v.SecretID), types.Int64Value(v.SecretVersion), types.StringValue(v.SecretField)
	var ds diag.Diagnostics
	m.Connections, ds = types.SetValueFrom(ctx, profileConnType, v.Connections)
	d.Append(ds...)
	m.Objects, ds = types.SetValueFrom(ctx, profileObjectType, v.Objects)
	d.Append(ds...)
}

func (r *profileResource) await(ctx context.Context, out *client.Response, event string, m *profileModel, state *tfsdk.State, d *diag.Diagnostics) error {
	var op struct {
		ID, OrganizationID, ProjectID, Type string
		Target                              struct{ ID, Type, ResourceName string }
	}
	if out.StatusCode != 202 || out.Decode(&op) != nil || op.Type != event || !profileUUID.MatchString(op.ID) || op.Target.Type != "executionProfile" {
		return errors.New("Warehouse did not return the expected execution profile operation")
	}
	slug, err := m.target(op.OrganizationID, op.ProjectID, op.Target.ID, op.Target.ResourceName)
	if err != nil {
		return err
	}
	m.ID, m.UUID = types.StringValue(slug), types.StringValue(op.Target.ID)
	m.ResourceName = types.StringValue(op.Target.ResourceName)
	m.OperationID = types.StringValue(op.ID)
	switch event {
	case "CreateExecutionProfile":
		m.Status = types.StringValue("creating")
	case "RotateExecutionProfile":
		m.Status = types.StringValue("rotating")
	case "DeleteExecutionProfile":
		m.Status = types.StringValue("deleting")
	}
	d.Append(setKnown(ctx, state, m)...)
	if d.HasError() {
		return errors.New("Warehouse accepted the profile operation but its identity could not be retained")
	}
	loc := client.OrgPath(op.OrganizationID, "operations", op.ID)
	if out.Header.Get("Location") != loc {
		return errors.New("Warehouse returned a mismatched execution profile operation Location")
	}
	if secs, e := strconv.ParseInt(out.Header.Get("Retry-After"), 10, 32); e == nil && secs > 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("profile operation %s: %w", op.ID, ctx.Err())
		case <-time.After(time.Duration(secs) * time.Second):
		}
	}
	if err := r.client.Wait(ctx, service, loc); err != nil {
		return fmt.Errorf("profile operation %s: %w", op.ID, err)
	}
	return nil
}
