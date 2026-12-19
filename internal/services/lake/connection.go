package lake

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	connectionKind = kind{"pipeline_connection", "pipeline-connections", "lpc", "A scoped connection to a Lake pipeline source. Private creation inputs are sensitive and retained in state. An imported connection can be managed by its public identity alone. No implicit renewal or replacement."}
	pipelineName   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	counter        = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

type connectionView struct {
	Producer, ResourceID, ReservedBytes, BacklogBytes string
	SubscriptionCount                                 *int64
	OldestAt                                          *string
}

type itemTimes struct {
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

type connectionFields struct {
	identity
	itemTimes
	Producer      types.String `tfsdk:"producer"`
	ResourceID    types.String `tfsdk:"resource_id"`
	BlockingCode  types.String `tfsdk:"blocking_code"`
	Subscriptions types.Int64  `tfsdk:"subscription_count"`
	Reserved      types.String `tfsdk:"reserved_bytes"`
	Backlog       types.String `tfsdk:"backlog_bytes"`
	Oldest        types.String `tfsdk:"oldest_at"`
}
type connectionModel struct {
	connectionFields
	async
	Selector types.String `tfsdk:"selector"`
	Start    types.String `tfsdk:"start"`
	Format   types.String `tfsdk:"format"`
	Fields   types.Map    `tfsdk:"required_fields"`
	Options  types.Map    `tfsdk:"options"`
	Renewal  types.Int64  `tfsdk:"renewal_generation"`
}

func addConnectionSchema(a map[string]schema.Attribute) {
	a["created_at"] = immutable("Creation time.")
	a["updated_at"] = computed("Last change time.")
	a["project_id"] = schema.StringAttribute{Required: true, Description: "Project ID (prj_)."}
	a["name"] = schema.StringAttribute{Required: true, Description: "Immutable connection name."}
	a["producer"] = schema.StringAttribute{Required: true, Description: "objects, databases or hostedqueues."}
	a["resource_id"] = schema.StringAttribute{Required: true, Description: "Bucket (bkt_), database (dbi_) or Kafka cluster (hqc_)."}
	a["selector"] = schema.StringAttribute{Optional: true, Sensitive: true, Description: "Exact prefix, database.schema.table or Kafka topic. Required at creation."}
	a["start"] = schema.StringAttribute{Optional: true, Sensitive: true, Description: "Explicit initial source position. Required at creation."}
	a["format"] = schema.StringAttribute{Optional: true, Sensitive: true, Description: "Source format. Omit for database feeds."}
	a["required_fields"] = schema.MapAttribute{Optional: true, Sensitive: true, ElementType: types.StringType, Description: "Column names and Lake types. Required at creation."}
	a["options"] = schema.MapAttribute{Optional: true, Sensitive: true, ElementType: types.StringType, Description: "Producer-specific options. Never include credentials."}
	a["renewal_generation"] = schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0), Description: "Start at zero. Increment by one to explicitly renew the same scope with the configured provider identity."}
	a["blocking_code"] = computed("Reason access is blocked.")
	a["subscription_count"] = schema.Int64Attribute{Computed: true, Description: "Number of bound subscriptions."}
	a["reserved_bytes"] = computed("Reserved capture bytes as a decimal string.")
	a["backlog_bytes"] = computed("Backlog bytes as a decimal string.")
	a["oldest_at"] = computed("Time of the oldest outstanding input.")
}

func (v *record) validateConnection() error {
	if !validID(v.ResourceID, producerPrefix[v.Producer]) ||
		v.SubscriptionCount == nil || *v.SubscriptionCount < 0 || !counter.MatchString(v.ReservedBytes) || !counter.MatchString(v.BacklogBytes) {
		return errors.New("the Lake API returned an invalid pipeline connection")
	}
	return nil
}

func (m *connectionModel) readConnection(v *record) {
	m.CreatedAt, m.UpdatedAt = types.StringValue(v.CreatedAt), types.StringValue(v.UpdatedAt)
	m.Producer, m.ResourceID = types.StringValue(v.Producer), types.StringValue(v.ResourceID)
	m.BlockingCode = types.StringPointerValue(v.BlockingCode)
	m.Subscriptions = types.Int64PointerValue(v.SubscriptionCount)
	m.Reserved, m.Backlog = types.StringValue(v.ReservedBytes), types.StringValue(v.BacklogBytes)
	m.Oldest = types.StringPointerValue(v.OldestAt)
}

func (m *connectionModel) matches(v *record) bool {
	return m.Producer.ValueString() == v.Producer && m.ResourceID.ValueString() == v.ResourceID && m.Name.ValueString() == v.Name
}

// A saved plan predating another person's renewal must not overwrite or
// delete that grant. The public metadata carries updatedAt, not an ETag.
func (m *connectionModel) sameGrant(v *record) bool {
	return m.matches(v) && m.UpdatedAt.ValueString() == v.UpdatedAt && m.Status.ValueString() == v.Status
}

func (m *connectionModel) create(ctx context.Context, d *diag.Diagnostics) map[string]any {
	fields, options, ok := m.validate(ctx, true, d)
	if !ok {
		if !d.HasError() {
			d.AddError("Incomplete pipeline connection", "Resolve every source field before creation.")
		}
		return nil
	}
	body := map[string]any{"name": m.Name.ValueString(), "producer": m.Producer.ValueString(), "resourceId": m.ResourceID.ValueString(),
		"selector": m.Selector.ValueString(), "start": m.Start.ValueString(), "requiredFields": fields}
	if known(m.Format) {
		body["format"] = m.Format.ValueString()
	}
	if known(m.Options) {
		body["options"] = options
	}
	return body
}

func connectionPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var next, prior connectionModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &next)...)
	if d.HasError() {
		return
	}
	if req.State.Raw.IsNull() {
		next.validate(ctx, true, d)
		return
	}
	d.Append(req.State.Get(ctx, &prior)...)
	if !d.HasError() {
		next.checkChange(&prior, d)
	}
}

func (m *connectionModel) checkChange(prior *connectionModel, d *diag.Diagnostics) {
	if !m.Project.Equal(prior.Project) || !m.Name.Equal(prior.Name) || !m.Producer.Equal(prior.Producer) || !m.ResourceID.Equal(prior.ResourceID) ||
		!m.Selector.Equal(prior.Selector) || !m.Start.Equal(prior.Start) || !m.Format.Equal(prior.Format) || !m.Fields.Equal(prior.Fields) || !m.Options.Equal(prior.Options) {
		d.AddError("Pipeline connection scope is immutable", "Create a separate connection for a different source. For imports, omit selector, start, format, required_fields and options because Lake returns only public metadata.")
	}
	if m.Renewal.IsUnknown() || (!m.Renewal.Equal(prior.Renewal) && (m.Renewal.ValueInt64() <= 0 || m.Renewal.ValueInt64()-1 != prior.Renewal.ValueInt64())) {
		d.AddAttributeError(path.Root("renewal_generation"), "Invalid renewal_generation", "Increment renewal_generation by one only to explicitly renew this grant.")
	}
}

func (r *catalogResource) updateConnection(ctx context.Context, next, prior *connectionModel, state *tfsdk.State, d *diag.Diagnostics) {
	next.checkChange(prior, d)
	if d.HasError() {
		return
	}
	if next.Renewal.Equal(prior.Renewal) {
		prior.Timeout = next.Timeout
		d.Append(state.Set(ctx, prior)...)
		return
	}
	live, err := r.get(ctx, r.client, prior.base(), false)
	if err != nil {
		report(d, err)
		return
	}
	if !prior.sameGrant(live) ||
		live.Status != "blocked" && live.Status != "active" && live.Status != "failed" {
		report(d, errors.New("the pipeline connection changed or cannot be renewed in its current state, refresh and plan again"))
		return
	}
	out, err := mutate(ctx, r.client, "POST", prior.item(r.client, connectionKind, "renew"), struct{}{}, "")
	if err == nil {
		err = r.await(ctx, out, "RenewPipelineConnection", next, state, d)
	}
	if err != nil {
		var failed *client.OperationError
		if errors.As(err, &failed) {
			// A rejected renewal did not advance the local generation.
			prior.OperationID = next.OperationID
			d.Append(state.Set(ctx, prior)...)
		}
		report(d, err)
		return
	}
	r.refresh(ctx, next, state, d, false)
}

var producerPrefix = map[string]string{"objects": "bkt", "databases": "dbi", "hostedqueues": "hqc"}

func (m *connectionModel) validate(ctx context.Context, creating bool, d *diag.Diagnostics) (map[string]string, map[string]string, bool) {
	invalid := func(detail string) { d.AddError("Invalid pipeline connection", detail) }
	if known(m.Name) && !pipelineName.MatchString(m.Name.ValueString()) {
		invalid("Use 1 to 63 lowercase letters, digits, underscores or hyphens, starting with a letter.")
	}
	if known(m.Renewal) && (m.Renewal.ValueInt64() < 0 || creating && m.Renewal.ValueInt64() != 0) {
		invalid("Start renewal_generation at zero.")
	}
	p := m.Producer.ValueString()
	if known(m.Producer) {
		prefix := producerPrefix[p]
		if prefix == "" {
			invalid("Use objects, databases or hostedqueues.")
		} else if known(m.ResourceID) && !validID(m.ResourceID.ValueString(), prefix) {
			invalid("Use the producer's " + prefix + "_ resource ID.")
		}
	}
	// Import has no authority to read the private selector. Leave the
	// entire creation scope unset for metadata-only management.
	if !creating && m.Selector.IsNull() && m.Start.IsNull() && m.Fields.IsNull() && m.Format.IsNull() && m.Options.IsNull() {
		return nil, nil, false
	}
	if m.Selector.IsNull() || m.Start.IsNull() || m.Fields.IsNull() {
		invalid("Provide selector, start and required_fields when creating a connection.")
		return nil, nil, false
	}
	if !known(m.Producer) || !known(m.Selector) || !known(m.Start) || !known(m.Fields) || m.Format.IsUnknown() || m.Options.IsUnknown() {
		return nil, nil, false
	}
	for _, values := range []types.Map{m.Fields, m.Options} {
		for _, v := range values.Elements() {
			if v.IsUnknown() {
				return nil, nil, false
			}
			if v.IsNull() {
				invalid("Omit null values from source fields and options.")
				return nil, nil, false
			}
		}
	}
	fields, options := map[string]string{}, map[string]string{}
	d.Append(m.Fields.ElementsAs(ctx, &fields, false)...)
	if known(m.Options) {
		d.Append(m.Options.ElementsAs(ctx, &options, false)...)
	}
	if len(fields) < 1 || len(fields) > 128 {
		invalid("Provide 1 to 128 required fields.")
	}
	for name, typ := range fields {
		if !namePattern.MatchString(name) || !validType(typ) {
			invalid("Use lowercase SQL field names and supported Lake column types.")
			break
		}
	}
	if err := validateSource(p, m.Selector.ValueString(), m.Start.ValueString(), m.Format.ValueString(), fields, options); err != nil {
		invalid(err.Error())
	}
	if p == "databases" && !m.Format.IsNull() {
		invalid("Omit format for native database sources.")
	}
	for _, key := range strings.Split(options["key"], ",") {
		if key != "" && fields[key] == "" {
			invalid("Each primary key column must be in required_fields.")
			break
		}
	}
	return fields, options, !d.HasError()
}
