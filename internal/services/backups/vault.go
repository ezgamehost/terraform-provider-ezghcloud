package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type vaultModel struct {
	ID                   types.String `tfsdk:"id"`
	OrganizationID       types.String `tfsdk:"organization_id"`
	ProjectID            types.String `tfsdk:"project_id"`
	ResourceName         types.String `tfsdk:"resource_name"`
	Name                 types.String `tfsdk:"name"`
	Tags                 types.Map    `tfsdk:"tags"`
	StorageTier          types.String `tfsdk:"storage_tier"`
	S3                   *s3Model     `tfsdk:"s3"`
	MinimumRetentionDays types.Int64  `tfsdk:"minimum_retention_days"`
	KeepData             types.Bool   `tfsdk:"keep_data"`
	Status               types.String `tfsdk:"status"`
	OperationID          types.String `tfsdk:"operation_id"`
	OperationTimeout     types.String `tfsdk:"operation_timeout"`
}
type s3Model struct {
	Endpoint               types.String `tfsdk:"endpoint"`
	Region                 types.String `tfsdk:"region"`
	Bucket                 types.String `tfsdk:"bucket"`
	AccessKeyID            types.String `tfsdk:"access_key_id"`
	SecretAccessKey        types.String `tfsdk:"secret_access_key"`
	SecretAccessKeyVersion types.Int64  `tfsdk:"secret_access_key_version"`
}
type vaultView struct {
	Slug, ResourceName, Name, Status, Kind string
	StorageTier                            json.RawMessage
	Tags                                   map[string]string
	S3                                     *struct{ Endpoint, Region, Bucket, AccessKeyID string }
	Protection                             *struct{ MinimumRetentionDays int64 }
}

type vaultResource struct{ client *client.Client }

func (*vaultResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_backups_vault"
}

func (*vaultResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	required := func(d string) schema.StringAttribute {
		return schema.StringAttribute{Required: true, Description: d + " Changing it replaces the vault.", PlanModifiers: replace}
	}
	resp.Schema = schema.Schema{Description: "Where backups are stored: EZGH Object Storage, or a bucket of your own with any S3-compatible provider (s3). Destroying it deletes every recovery point in it, and is refused while a plan stores backups in it or while its protection still keeps a recovery point.", Attributes: map[string]schema.Attribute{
		"id":              computed("Vault ID (bkv_)."),
		"organization_id": computed("Organization managed by the configured provider."),
		"project_id":      required("Project identifier."),
		"resource_name":   computed("IAM resource name."),
		"name":            schema.StringAttribute{Required: true, Description: "Vault name. Changes in place."},
		"tags":            tagsAttribute(),
		"storage_tier": schema.StringAttribute{Optional: true, Computed: true,
			// Older state has no tier. Without refresh, the first update must be free to learn it.
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
			Description:   "EZGH Object Storage tier, standard or economy. Omit to use standard on creation or keep an existing vault's tier. Cannot be set with s3. Changing the tier replaces the vault and deletes its recovery points."},
		"s3": schema.SingleNestedAttribute{Optional: true, Description: "Your own bucket, tested before the vault is created: if the test fails, nothing is created. Left out, the vault is in EZGH Object Storage. Adding or removing it replaces the vault.", Attributes: map[string]schema.Attribute{
			"endpoint":      required("The provider's endpoint, https://host, on port 443."),
			"region":        required("The bucket's region, as the provider names it."),
			"bucket":        required("The bucket."),
			"access_key_id": schema.StringAttribute{Required: true, Description: "The access key ID. Changes in place, sending secret_access_key with it. After a destroy, keep the key valid until the vault's objects are gone from your bucket."},
			"secret_access_key": schema.StringAttribute{Required: true, Sensitive: true, WriteOnly: true,
				Description: "The secret access key. Never stored in the plan or state; needs Terraform 1.11 or later. To send a new one, change access_key_id or secret_access_key_version too."},
			"secret_access_key_version": schema.Int64Attribute{Optional: true, Description: "Any number. Change it when secret_access_key changes, so Terraform sends the new one."},
		}},
		"minimum_retention_days": schema.Int64Attribute{Optional: true, Description: "Protects a vault in EZGH Object Storage: nobody can delete a recovery point in it until this many days after its backup finished, 1 to 3650, and the project can't be deleted while the vault holds one still inside that window. It can be raised in place, never lowered or removed, and can take up to a day to cover everything the vault holds."},
		"keep_data":              schema.BoolAttribute{Optional: true, Description: "With s3: destroying the vault leaves its objects in your bucket. Its encryption key is destroyed all the same, so they can never be restored, by anyone. Apply it before destroying. It also lets a vault whose bucket can't be reached, or has lost recovery points, be destroyed."},
		"status":                 schema.StringAttribute{Computed: true, Description: "creating, available, degraded, failed or deleting."},
		"operation_id":           schema.StringAttribute{Computed: true, Description: "The operation that created the vault; unavailable on import.", PlanModifiers: keep},
		"operation_timeout":      schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultTimeout), Description: "Maximum wait for creating or destroying the vault, for example 60m."},
	}}
}
func (r *vaultResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}

func validTier(tier string) bool { return tier == "standard" || tier == "economy" }

func checkTier(d *diag.Diagnostics, tier types.String, s3 bool) {
	if !known(tier) {
		return
	}
	if s3 {
		d.AddAttributeError(path.Root("storage_tier"), "Cannot set storage_tier with s3", "Remove storage_tier to use your own bucket.")
	} else if !validTier(tier.ValueString()) {
		d.AddAttributeError(path.Root("storage_tier"), "Invalid storage_tier", "Use standard or economy.")
	}
}

func (*vaultResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var days types.Int64
	var s3 types.Object
	var tier types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("minimum_retention_days"), &days)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("s3"), &s3)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("storage_tier"), &tier)...)
	checkTier(&resp.Diagnostics, tier, known(s3))
	var keepData types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("keep_data"), &keepData)...)
	if keepData.ValueBool() && s3.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("keep_data"), "Only a vault in your own bucket can keep its data", "Remove keep_data, or add s3.")
	}
	if !known(days) {
		return
	}
	if known(s3) {
		resp.Diagnostics.AddAttributeError(path.Root("minimum_retention_days"), "Only a vault in EZGH Object Storage can be protected", "Remove minimum_retention_days, or remove s3.")
	}
	if days.ValueInt64() < 1 || days.ValueInt64() > 3650 {
		resp.Diagnostics.AddAttributeError(path.Root("minimum_retention_days"), "Invalid minimum_retention_days", "Use 1 to 3650 days.")
	}
}

// checkProtection refuses lowering or removing a protected vault's minimum retention.
func checkProtection(d *diag.Diagnostics, id string, from, to types.Int64) {
	if from.IsNull() || to.IsUnknown() || to.ValueInt64() >= from.ValueInt64() {
		return
	}
	d.AddAttributeError(path.Root("minimum_retention_days"), "A vault's protection can't be shortened or removed",
		fmt.Sprintf("Vault %s keeps every recovery point for at least %d days. Set minimum_retention_days to %d or more.", id, from.ValueInt64(), from.ValueInt64()))
}

func (*vaultResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var tier types.String
	var s3 types.Object
	if !req.Plan.Raw.IsNull() {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("storage_tier"), &tier)...)
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("s3"), &s3)...)
		// The default belongs only to a new managed vault. Imports and updates keep their tier.
		if tier.IsNull() && known(s3) {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("storage_tier"), types.StringNull())...)
		} else if tier.IsNull() && s3.IsNull() && req.State.Raw.IsNull() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("storage_tier"), "standard")...)
		}
	}
	if req.State.Raw.IsNull() || resp.Diagnostics.HasError() {
		return
	}
	var state vaultModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	warn := func() {
		if !state.MinimumRetentionDays.IsNull() {
			resp.Diagnostics.AddWarning("Vault "+state.ID.ValueString()+" is protected",
				fmt.Sprintf("Destroying it fails while it holds a recovery point whose backup finished in the last %d days. Plans destroyed with it are destroyed first, so backups stop.", state.MinimumRetentionDays.ValueInt64()))
		}
	}
	if req.Plan.Raw.IsNull() {
		warn()
		return
	}
	if s3.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("s3"), "Unknown vault destination", "Resolve s3 before planning a change to an existing vault. Switching destinations replaces the vault.")
		return
	}
	if tier.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("storage_tier"), "Unknown storage tier", "Resolve storage_tier before planning a change to an existing vault. A different tier replaces the vault.")
		return
	}
	var days types.Int64
	var project types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("minimum_retention_days"), &days)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("project_id"), &project)...)
	moved := s3.IsNull() != (state.S3 == nil)
	if moved {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("s3"))
	}
	if !moved && known(tier) && state.StorageTier.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("storage_tier"), "Vault storage tier missing from state",
			"Run a plan with refresh enabled before choosing a tier for this vault. A different tier replaces the vault.")
		return
	}
	changedTier := !moved && known(tier) && !tier.Equal(state.StorageTier)
	if changedTier {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("storage_tier"))
		resp.Diagnostics.AddAttributeWarning(path.Root("storage_tier"), "Changing the storage tier replaces the vault",
			"Terraform can delete the old vault and its recovery points before the new vault is available. To keep them, create a separate vault and direct future backups to it.")
	} else if tier.IsNull() && s3.IsNull() && !project.Equal(state.ProjectID) && state.StorageTier.ValueString() == "economy" {
		resp.Diagnostics.AddAttributeWarning(path.Root("storage_tier"), "The replacement vault defaults to Standard",
			"Changing project_id creates a new vault. Set storage_tier to economy to keep using Economy.")
	}
	if moved || changedTier || !project.Equal(state.ProjectID) {
		warn() // a new vault: its protection is its own
		return
	}
	checkProtection(&resp.Diagnostics, state.ID.ValueString(), state.MinimumRetentionDays, days)
}

func (r *vaultResource) path(m vaultModel, extra ...string) string {
	return client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "vaults", append([]string{m.ID.ValueString()}, extra...)...)
}

// secretKey reads the write-only secret access key, which only the configuration has.
func secretKey(ctx context.Context, config tfsdk.Config, d *diag.Diagnostics) string {
	var secret types.String
	d.Append(config.GetAttribute(ctx, path.Root("s3").AtName("secret_access_key"), &secret)...)
	if secret.ValueString() == "" {
		d.AddAttributeError(path.Root("s3").AtName("secret_access_key"), "Missing secret access key", "secret_access_key is empty.")
	}
	return secret.ValueString()
}

func (r *vaultResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m vaultModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	tags, d := stringMap(ctx, m.Tags)
	resp.Diagnostics.Append(d...)
	body := map[string]any{"name": m.Name.ValueString(), "kind": "ezgh", "tags": tags}
	// The plan includes the default, but older APIs require an omitted tier to stay omitted.
	var tier types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("storage_tier"), &tier)...)
	checkTier(&resp.Diagnostics, tier, m.S3 != nil)
	if tier.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("storage_tier"), "Unknown storage tier", "Resolve storage_tier before creating a vault.")
	} else if known(tier) {
		body["storageTier"] = tier.ValueString()
	}
	if !m.MinimumRetentionDays.IsNull() {
		body["minimumRetentionDays"] = m.MinimumRetentionDays.ValueInt64()
	}
	if s := m.S3; s != nil {
		body["kind"] = "s3"
		body["s3"] = map[string]any{"endpoint": s.Endpoint.ValueString(), "region": s.Region.ValueString(), "bucket": s.Bucket.ValueString(),
			"accessKeyId": s.AccessKeyID.ValueString(), "secretAccessKey": secretKey(ctx, req.Config, &resp.Diagnostics)}
	}
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	out, err := write(ctx, r.client.WithTimeout(slowTimeout), "POST", client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "vaults"), body)
	if err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	id, err := operationResourceID(out.Body)
	if err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	m.ID, m.OrganizationID = types.StringValue(id), types.StringValue(r.client.OrganizationID)
	m.Status, m.OperationID = types.StringValue("creating"), operationID(out)
	resp.Diagnostics.Append(setKnown(ctx, &resp.State, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err = waitResponse(ctx, r.client, out); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			resp.Diagnostics.AddWarning("Vault still being created", fmt.Sprintf("Vault %s was still being created when the wait ended. The next refresh or apply waits for operation %s.", id, m.OperationID.ValueString()))
			return
		}
		apiError(&resp.Diagnostics, "Vault "+id+" wasn't created", err)
		return
	}
	r.refresh(ctx, &m, &resp.State, &resp.Diagnostics)
}

func (r *vaultResource) read(ctx context.Context, m *vaultModel) error {
	out, err := r.client.Do(ctx, service, "GET", r.path(*m), nil)
	if err != nil {
		return err
	}
	var v vaultView
	if err = out.Decode(&v); err != nil {
		return err
	}
	return m.fromAPI(ctx, v, r.client.OrganizationID)
}
func (r *vaultResource) refresh(ctx context.Context, m *vaultModel, state *tfsdk.State, d *diag.Diagnostics) {
	if err := r.read(ctx, m); err != nil {
		apiError(d, requestFailed, err)
		return
	}
	d.Append(state.Set(ctx, m)...)
}

// A legacy managed response omits storageTier. Only external buckets can return an explicit null.
func (v vaultView) tier() (types.String, error) {
	if v.Kind == "s3" && v.S3 != nil && (v.StorageTier == nil || string(v.StorageTier) == "null") {
		return types.StringNull(), nil
	}
	if v.Kind == "ezgh" && v.S3 == nil {
		if v.StorageTier == nil {
			return types.StringValue("standard"), nil
		}
		var tier string
		if json.Unmarshal(v.StorageTier, &tier) == nil && validTier(tier) {
			return types.StringValue(tier), nil
		}
	}
	return types.StringNull(), errors.New("Backups returned an invalid vault kind or storage tier")
}

// fromAPI reads the vault. The API never returns the secret key, and its version is the configuration's.
func (m *vaultModel) fromAPI(ctx context.Context, v vaultView, org string) error {
	tier, err := v.tier()
	if err != nil {
		return err
	}
	if (known(m.StorageTier) && !m.StorageTier.Equal(tier)) || (m.S3 != nil && v.S3 == nil) {
		return fmt.Errorf("Backups did not confirm the immutable storage tier for vault %s", m.ID.ValueString())
	}
	m.StorageTier = tier
	m.ID, m.OrganizationID, m.ResourceName = types.StringValue(v.Slug), types.StringValue(org), types.StringValue(v.ResourceName)
	m.Name, m.Tags, m.Status = types.StringValue(v.Name), mapValue(ctx, v.Tags), types.StringValue(v.Status)
	version := types.Int64Null()
	if m.S3 != nil {
		version = m.S3.SecretAccessKeyVersion
	}
	m.S3 = nil
	if s := v.S3; s != nil {
		m.S3 = &s3Model{Endpoint: types.StringValue(s.Endpoint), Region: types.StringValue(s.Region), Bucket: types.StringValue(s.Bucket),
			AccessKeyID: types.StringValue(s.AccessKeyID), SecretAccessKeyVersion: version}
	}
	m.MinimumRetentionDays = types.Int64Null()
	if v.Protection != nil {
		m.MinimumRetentionDays = types.Int64Value(v.Protection.MinimumRetentionDays)
	}
	if !known(m.OperationID) {
		m.OperationID = types.StringValue("")
	}
	if m.OperationTimeout.IsNull() {
		m.OperationTimeout = types.StringValue(defaultTimeout)
	}
	return nil
}

func (r *vaultResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vaultModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	if err := r.read(ctx, &m); err != nil {
		missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err)
		if missing {
			resp.State.RemoveResource(ctx)
			return
		}
		apiError(&resp.Diagnostics, requestFailed, e)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if m.Status.ValueString() != "creating" || m.OperationID.ValueString() == "" {
		return
	}
	// An earlier apply stopped waiting for it.
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, &resp.Diagnostics)
	defer cancel()
	if err := r.client.Wait(ctx, service, client.OrgPath(r.client.OrganizationID, "operations", m.OperationID.ValueString())); err != nil {
		apiError(&resp.Diagnostics, "Vault "+m.ID.ValueString()+" wasn't created", err)
		return
	}
	r.refresh(ctx, &m, &resp.State, &resp.Diagnostics)
}

func (r *vaultResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old vaultModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	// A value unknown at plan is only known now.
	checkProtection(&resp.Diagnostics, m.ID.ValueString(), old.MinimumRetentionDays, m.MinimumRetentionDays)
	body := map[string]any{}
	if !m.Name.Equal(old.Name) {
		body["name"] = m.Name.ValueString()
	}
	if !m.Tags.Equal(old.Tags) {
		tags, d := stringMap(ctx, m.Tags)
		resp.Diagnostics.Append(d...)
		body["tags"] = tags
	}
	if m.S3 != nil && old.S3 != nil && (!m.S3.AccessKeyID.Equal(old.S3.AccessKeyID) || !m.S3.SecretAccessKeyVersion.Equal(old.S3.SecretAccessKeyVersion)) {
		body["s3"] = map[string]any{"accessKeyId": m.S3.AccessKeyID.ValueString(), "secretAccessKey": secretKey(ctx, req.Config, &resp.Diagnostics)}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if len(body) > 0 {
		if _, err := write(ctx, r.client.WithTimeout(slowTimeout), "PATCH", r.path(m), body); err != nil && !(unanswered(err) && r.applied(ctx, m, old, body)) {
			apiError(&resp.Diagnostics, requestFailed, err)
			return
		}
	}
	if !m.MinimumRetentionDays.Equal(old.MinimumRetentionDays) {
		body = map[string]any{"minimumRetentionDays": m.MinimumRetentionDays.ValueInt64()}
		if _, err := write(ctx, r.client, "POST", r.path(m, "protect"), body); err != nil && !(unanswered(err) && r.applied(ctx, m, old, body)) {
			apiError(&resp.Diagnostics, requestFailed, err)
			return
		}
	}
	r.refresh(ctx, &m, &resp.State, &resp.Diagnostics)
}

// applied reads the vault back after a change whose answer was lost: whether it has all of body's fields.
// A new secret access key can't be read back, so it counts only when it came with a new access key ID.
func (r *vaultResource) applied(ctx context.Context, m, old vaultModel, body map[string]any) bool {
	now := m
	if r.read(ctx, &now) != nil {
		return false
	}
	for field := range body {
		same := false
		switch field {
		case "name":
			same = now.Name.Equal(m.Name)
		case "tags":
			same = now.Tags.Equal(m.Tags)
		case "s3":
			same = now.S3 != nil && now.S3.AccessKeyID.Equal(m.S3.AccessKeyID) && !m.S3.AccessKeyID.Equal(old.S3.AccessKeyID)
		case "minimumRetentionDays":
			same = now.MinimumRetentionDays.Equal(m.MinimumRetentionDays)
		}
		if !same {
			return false
		}
	}
	return true
}

// busyWith is the unfinished operation that a refusal names, or "".
func busyWith(err error) string {
	var e *client.Error
	var id string
	if errors.As(err, &e) && e.Code == "operation_in_progress" {
		_ = json.Unmarshal(e.Details["operationId"], &id)
	}
	return id
}

// Delete leaves the vault in state unless the API says it's gone: every error keeps it there.
func (r *vaultResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m vaultModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	target := r.path(m)
	if m.KeepData.ValueBool() {
		target += "?keepData=true"
	}
	out, err := write(ctx, r.client, "DELETE", target, nil)
	// The vault is still being created or deleted, by an apply that stopped waiting: wait, then ask again.
	for tries := 0; tries < 3 && busyWith(err) != ""; tries++ {
		if waitErr := r.client.Wait(ctx, service, client.OrgPath(r.client.OrganizationID, "operations", busyWith(err))); ctx.Err() != nil {
			err = waitErr
			break
		}
		out, err = write(ctx, r.client, "DELETE", target, nil)
	}
	if err == nil {
		err = waitResponse(ctx, r.client, out)
	}
	if err == nil {
		return
	}
	var e *client.Error
	if errors.As(err, &e) && e.Code == "vault_protected" {
		apiError(&resp.Diagnostics, "Vault "+m.ID.ValueString()+" is protected and wasn't destroyed", err)
		return
	}
	if missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err); !missing {
		apiError(&resp.Diagnostics, requestFailed, e)
	}
}
func (r *vaultResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importState(ctx, r.client, "bkv_", req, resp)
}
