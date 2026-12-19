package warehouse

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	data "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type profileResource struct{ client *client.Client }
type profileLookup struct{ client *client.Client }

func (*profileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_warehouse_execution_profile"
}
func (*profileLookup) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_warehouse_execution_profile"
}
func (r *profileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}
func (l *profileLookup) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &l.client)
}

// Lookups expose this projection only. A resource additionally tracks the
// declared policy and the Secret reference, never a password or verifier.
type profileMetadata struct {
	ID           types.String `tfsdk:"id"`
	UUID         types.String `tfsdk:"profile_uuid"`
	Org          types.String `tfsdk:"organization_id"`
	Project      types.String `tfsdk:"project_id"`
	Warehouse    types.String `tfsdk:"warehouse_id"`
	ResourceName types.String `tfsdk:"resource_name"`
	Region       types.String `tfsdk:"region"`
	Name         types.String `tfsdk:"name"`
	Status       types.String `tfsdk:"status"`
	FailureCode  types.String `tfsdk:"failure_code"`
	Revision     types.Int64  `tfsdk:"revision"`
	Consent      types.Bool   `tfsdk:"transfer_consent"`
	Staging      types.Bool   `tfsdk:"staging_enabled"`
	CreatedAt    types.String `tfsdk:"created_at"`
	UpdatedAt    types.String `tfsdk:"updated_at"`
}

type profileModel struct {
	profileMetadata
	User          types.String `tfsdk:"user"`
	SecretID      types.String `tfsdk:"secret_id"`
	SecretVersion types.Int64  `tfsdk:"secret_version"`
	SecretField   types.String `tfsdk:"secret_field"`
	Connections   types.Set    `tfsdk:"connections"`
	Objects       types.Set    `tfsdk:"objects"`
	OperationID   types.String `tfsdk:"operation_id"`
	Timeout       types.String `tfsdk:"operation_timeout"`
}

var (
	profileConnType   = types.ObjectType{AttrTypes: map[string]attr.Type{"name": types.StringType, "tables": types.SetType{ElemType: types.StringType}}}
	profileObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{"database": types.StringType, "table": types.StringType}}
	profileIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	profileField      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,255}$`)
	profileUUID       = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
)

func profileAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":              schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Execution profile ID (wep_) to use in a pipeline."},
		"profile_uuid":    schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Warehouse execution profile UUID."},
		"organization_id": schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Configured organization."},
		"project_id":      schema.StringAttribute{Required: true, Description: "Warehouse project ID (prj_)."},
		"warehouse_id":    schema.StringAttribute{Required: true, Description: "Warehouse ID (whs_)."},
		"resource_name":   schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Execution profile IAM resource name."},
		"region":          schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Warehouse region."},
		"name":            schema.StringAttribute{Required: true, Description: "Immutable execution profile name."},
		"user":            schema.StringAttribute{Required: true, Sensitive: true, Description: "Available managed SQL user. Immutable."},
		"secret_id":       schema.StringAttribute{Required: true, Sensitive: true, Description: "Secret ID (sec_) for the managed SQL user. Supply only its ID."},
		"secret_version":  schema.Int64Attribute{Required: true, Sensitive: true, Description: "Pinned Secret version, 1 to 2147483647. A reference change requests rotation."},
		"secret_field":    schema.StringAttribute{Required: true, Sensitive: true, Description: "Field name within the pinned Secret."},
		"connections": schema.SetNestedAttribute{Optional: true, Computed: true, Sensitive: true, Default: setdefault.StaticValue(types.SetValueMust(profileConnType, nil)), Description: "Up to 32 named database connections, each limited to 1 to 32 literal table names. Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"name":   schema.StringAttribute{Required: true},
				"tables": schema.SetAttribute{Required: true, ElementType: types.StringType},
			}},
		},
		"objects": schema.SetNestedAttribute{Optional: true, Computed: true, Sensitive: true, Default: setdefault.StaticValue(types.SetValueMust(profileObjectType, nil)), Description: "Up to 32 exact local database and table pairs. Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"database": schema.StringAttribute{Required: true},
				"table":    schema.StringAttribute{Required: true},
			}},
		},
		"transfer_consent":  schema.BoolAttribute{Required: true, Description: "Permit transfers that may make data accessible to Warehouse administrators."},
		"staging_enabled":   schema.BoolAttribute{Required: true, Description: "Allow staged imports with transfer consent."},
		"status":            schema.StringAttribute{Computed: true, Description: "Current execution profile status."},
		"failure_code":      schema.StringAttribute{Computed: true, Description: "Last failure code, if any."},
		"revision":          schema.Int64Attribute{Computed: true, Description: "Verified profile revision. Existing bindings keep their prior revision until reactivated."},
		"created_at":        schema.StringAttribute{Computed: true, PlanModifiers: keepString, Description: "Creation time."},
		"updated_at":        schema.StringAttribute{Computed: true, Description: "Last update time."},
		"operation_id":      schema.StringAttribute{Computed: true, Description: "Last operation started here. Unavailable on import."},
		"operation_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultTimeout), Description: "Maximum time to wait for a profile change. Defaults to 60m."},
	}
}

func (*profileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "A Warehouse execution profile with an immutable SQL user and scope. Changing its pinned Secret reference rotates the profile in place. A separate activation is required for a pipeline to use the new revision. Sensitive references and scope are retained in state.", Attributes: profileAttributes()}
}

func (*profileLookup) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := map[string]data.Attribute{}
	for name, field := range profileAttributes() {
		if field.IsSensitive() || name == "operation_id" || name == "operation_timeout" {
			continue
		}
		desc := field.GetDescription()
		switch name {
		case "id", "project_id", "warehouse_id":
			a[name] = data.StringAttribute{Required: true, Description: desc}
		case "revision":
			a[name] = data.Int64Attribute{Computed: true, Description: desc}
		case "transfer_consent", "staging_enabled":
			a[name] = data.BoolAttribute{Computed: true, Description: desc}
		default:
			a[name] = data.StringAttribute{Computed: true, Description: desc}
		}
	}
	resp.Schema = data.Schema{Attributes: a, Description: "Execution profile identity, revision, consent and status. Excludes Secret references and SQL scope."}
}

func hasPrefixID(s, prefix string) bool {
	return strings.HasPrefix(s, prefix+"_") && prefixedID.MatchString(s)
}
func profileOrg(s string) bool  { return hasPrefixID(s, "org") || profileUUID.MatchString(s) }
func profileName(s string) bool { return userName.MatchString(s) && !strings.HasPrefix(s, "ezgh_") }
func profileTable(s string) bool {
	return profileIdentifier.MatchString(s) && !strings.HasPrefix(s, "ezgh_")
}

func (m *profileModel) validate(ctx context.Context, applying bool, d *diag.Diagnostics) profileInput {
	invalid := func(k, why string) { d.AddAttributeError(path.Root(k), "Invalid execution profile", why) }
	for key, value := range map[string]types.String{"name": m.Name, "user": m.User} {
		if (known(value) || applying) && !profileName(value.ValueString()) {
			invalid(key, "Use a lowercase SQL name up to 32 characters without the reserved ezgh_ prefix.")
		}
	}
	for _, id := range []struct {
		key, prefix string
		value       types.String
	}{
		{"project_id", "prj", m.Project}, {"warehouse_id", "whs", m.Warehouse}, {"secret_id", "sec", m.SecretID},
	} {
		if (known(id.value) || applying) && !hasPrefixID(id.value.ValueString(), id.prefix) {
			invalid(id.key, "Use a prefixed "+id.prefix+"_ identifier.")
		}
	}
	if (known(m.SecretVersion) || applying) && (m.SecretVersion.ValueInt64() < 1 || m.SecretVersion.ValueInt64() > 2147483647) {
		invalid("secret_version", "Pin a version between 1 and 2147483647.")
	}
	if (known(m.SecretField) || applying) && !profileField.MatchString(m.SecretField.ValueString()) {
		invalid("secret_field", "Specify a valid field name in the pinned Secret.")
	}
	if applying && (!known(m.Consent) || !known(m.Staging)) || m.Staging.ValueBool() && known(m.Consent) && !m.Consent.ValueBool() {
		invalid("staging_enabled", "Explicit transfer consent is required for staging.")
	}
	if known(m.Timeout) {
		if t, err := time.ParseDuration(m.Timeout.ValueString()); err != nil || t <= 0 {
			invalid("operation_timeout", "Use a positive duration such as 60m.")
		}
	}
	body := profileInput{Name: m.Name.ValueString(), User: m.User.ValueString(), profileCredential: m.credential(), TransferConsent: m.Consent.ValueBoolPointer(), StagingEnabled: m.Staging.ValueBoolPointer()}
	scope := func(key string, set types.Set, target any) bool {
		value, err := set.ToTerraformValue(ctx)
		if err != nil || !value.IsFullyKnown() || set.IsNull() {
			if applying {
				invalid(key, "Supply an explicit, fully known scope.")
			}
			return false
		}
		if len(set.Elements()) > 32 || set.ElementsAs(ctx, target, false).HasError() {
			invalid(key, "Choose up to 32 distinct entries with exact names.")
			return false
		}
		return true
	}
	if scope("connections", m.Connections, &body.Connections) {
		if !validProfileConnections(body.Connections) {
			invalid("connections", "Use distinct managed connection names and 1 to 32 exact, lowercase table names per connection.")
		}
		for _, conn := range body.Connections {
			slices.Sort(conn.Tables)
		}
		slices.SortFunc(body.Connections, func(a, b profileConnection) int { return strings.Compare(a.Name, b.Name) })
	}
	if scope("objects", m.Objects, &body.Objects) {
		if !validProfileObjects(body.Objects) {
			invalid("objects", "Use exact lowercase database and table names outside reserved databases.")
		}
		slices.SortFunc(body.Objects, func(a, b profileObject) int {
			if a.Database != b.Database {
				return strings.Compare(a.Database, b.Database)
			}
			return strings.Compare(a.Table, b.Table)
		})
	}
	return body
}

func (r *profileResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m profileModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		m.validate(ctx, false, &resp.Diagnostics)
	}
}

func (m *profileModel) sameScope(other *profileModel) bool {
	return m.Project.Equal(other.Project) && m.Warehouse.Equal(other.Warehouse) && m.Name.Equal(other.Name) &&
		m.User.Equal(other.User) && m.Consent.Equal(other.Consent) && m.Staging.Equal(other.Staging) &&
		m.Connections.Equal(other.Connections) && m.Objects.Equal(other.Objects)
}

func (r *profileResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var before, after profileModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &before)...)
	d.Append(req.Plan.Get(ctx, &after)...)
	if !d.HasError() && !after.sameScope(&before) {
		d.AddError("Execution profile scope is immutable", "Create a separate profile to change the warehouse, name, SQL user, allowed tables or transfer policy.")
	}
}
