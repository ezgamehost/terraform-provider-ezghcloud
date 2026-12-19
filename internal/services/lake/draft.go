package lake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const maxDefinition = 1 << 20

var strongTag = regexp.MustCompile(`^"[!#-~\x80-\xff]+"$`)

func (m *pipelineModel) validateConfig(d *diag.Diagnostics) {
	if !m.Definition.IsNull() && (!m.File.IsNull() || !m.SHA256.IsNull()) || m.File.IsNull() != m.SHA256.IsNull() {
		d.AddError("Choose one pipeline definition", "Provide either definition or both definition_file and definition_sha256.")
	}
	if known(m.SHA256) && !digestPattern.MatchString(m.SHA256.ValueString()) {
		d.AddError("Invalid definition SHA-256", "Supply a bare, lowercase SHA-256 digest of the exact artifact bytes.")
	}
	if known(m.Definition) {
		if _, err := definitionName([]byte(m.Definition.ValueString())); err != nil {
			d.AddError("Invalid pipeline definition", err.Error())
		}
	}
}

func definitionName(raw []byte) (string, error) {
	// Lake owns graph semantics. Validate the wire envelope and references
	// locally, without echoing any input into diagnostics.
	var header struct {
		FormatVersion int                         `json:"formatVersion"`
		Name          string                      `json:"name"`
		Bot           string                      `json:"runAsBotId"`
		Trigger       jsontext.Value              `json:"trigger"`
		Budget        jsontext.Value              `json:"budget"`
		Nodes         []map[string]jsontext.Value `json:"nodes"`
	}
	if len(raw) == 0 || len(raw) > maxDefinition || jsonv2.Unmarshal(raw, &header) != nil || header.FormatVersion != 1 ||
		!pipelineName.MatchString(header.Name) || !validID(header.Bot, "bot") || header.Trigger.Kind() != '{' || header.Budget.Kind() != '{' ||
		len(header.Nodes) == 0 || len(header.Nodes) > 32 {
		return "", errors.New("Use one valid, duplicate-free version 1 JSON definition up to 1 MiB with a name, bot, trigger, budget and 1 to 32 steps.")
	}
	refs := map[string]string{"tableId": "ltb", "quarantineTableId": "ltb", "connectionId": "lpc", "warehouseId": "whs", "executionProfileId": "wep", "appId": "wfa", "workloadBotId": "bot"}
	for _, node := range header.Nodes {
		if node["id"].Kind() != '"' || node["kind"].Kind() != '"' {
			return "", errors.New("Every pipeline step needs an ID and kind.")
		}
		for key, prefix := range refs {
			var id string
			if value, ok := node[key]; ok && (jsonv2.Unmarshal(value, &id) != nil || !validID(id, prefix)) {
				return "", fmt.Errorf("Use a prefixed %s_ ID for %s.", prefix, key)
			}
		}
	}
	if err := checkDefinitionFields(raw); err != nil {
		return "", err
	}
	return header.Name, nil
}

// Check decoded member names, including escaped keys, without inspecting SQL
// or treating a column named "token" as a secret. Only a real node projection
// can map such a column to a Lake type. No values are copied into errors.
func checkDefinitionFields(raw []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			return nil
		}
		if err != nil || tok.Kind() == 'n' || dec.StackDepth() > 32 {
			return errors.New("Omit optional fields instead of using null and keep the definition within 32 levels.")
		}
		if tok.Kind() != '"' {
			continue
		}
		kind, n := dec.StackIndex(dec.StackDepth())
		if kind != '{' || n%2 == 0 {
			continue
		}
		key := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(tok.String()), "-", ""), "_", "")
		switch key {
		case "password", "credentials", "credential", "token", "secret", "secretvalue", "authorization", "apikey", "accesstoken", "clientsecret", "secretaccesskey", "privatekey", "connectionstring", "accesskey", "refreshtoken":
			parent := dec.StackPointer().Parent()
			if parent.Parent().Parent() == "/nodes" && (parent.LastToken() == "requiredFields" || parent.LastToken() == "optionalFields") {
				if value, err := dec.ReadToken(); err == nil && value.Kind() == '"' && validType(value.String()) {
					continue
				}
			}
			return errors.New("Remove credential fields from the definition. Use a pipeline connection or Warehouse execution profile.")
		}
	}
}

func (m *pipelineModel) document() (json.RawMessage, string, error) {
	var raw []byte
	switch {
	case known(m.Definition) && m.File.IsNull() && m.SHA256.IsNull():
		raw = []byte(m.Definition.ValueString())
	case m.Definition.IsNull() && known(m.File) && known(m.SHA256):
		// Bound the read even if the file changes while open. Never stage,
		// cache or place the artifact bytes in Terraform private state.
		file := m.File.ValueString()
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxDefinition {
			return nil, "", errors.New("Choose a readable regular definition_file up to 1 MiB.")
		}
		f, err := os.Open(file)
		if err != nil {
			return nil, "", errors.New("Cannot open definition_file.")
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, maxDefinition+1))
		if err != nil || len(raw) > maxDefinition {
			return nil, "", errors.New("Cannot read the complete definition_file within 1 MiB.")
		}
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != m.SHA256.ValueString() {
			return nil, "", errors.New("The file SHA-256 does not match definition_sha256. Review the artifact and create a fresh plan.")
		}
	default:
		return nil, "", errors.New("Provide definition or a local definition_file and its exact SHA-256.")
	}
	name, err := definitionName(raw)
	return raw, name, err
}

const (
	draftFence   = "draft_etag"
	draftContent = "draft_content_sha256"
)

func (m *pipelineModel) writes(prior *pipelineModel) bool {
	return (!m.File.IsNull() || !m.Definition.IsNull()) && (!m.File.Equal(prior.File) || !m.Definition.Equal(prior.Definition) || !m.SHA256.Equal(prior.SHA256))
}

func draftPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var next, old pipelineModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &next)...)
	if !req.State.Raw.IsNull() {
		d.Append(req.State.Get(ctx, &old)...)
		if !old.Project.Equal(next.Project) {
			d.AddError("Pipeline project is immutable", "Create a separate draft in another project.")
		}
	}
	if d.HasError() {
		return
	}
	if next.Definition.IsNull() && next.File.IsNull() && !req.State.Raw.IsNull() {
		return
	}
	if next.SHA256.IsUnknown() {
		d.AddError("Unknown definition SHA-256", "Bind the artifact to a known checksum before applying the plan.")
		return
	}
	if next.File.IsUnknown() || next.Definition.IsUnknown() {
		return
	}
	_, name, err := next.document()
	if err != nil {
		d.AddError("Invalid pipeline definition", err.Error())
		return
	}
	if known(old.Name) && old.Name.ValueString() != name {
		d.AddError("Pipeline name is immutable", "Use the same name in every revision or create a separate draft.")
	}
	if known(next.Definition) && !old.Definition.Equal(next.Definition) {
		d.AddWarning("Inline definition retained in state", "Sensitive values are hidden in ordinary output. Saved plans and state still contain inline SQL. Use definition_file and definition_sha256 to keep it out of state.")
	}
}

func (r *catalogResource) createDraft(ctx context.Context, m *pipelineModel, resp *resource.CreateResponse) {
	s, d := &resp.State, &resp.Diagnostics
	doc, name, err := m.document()
	if err != nil {
		d.AddError("Invalid pipeline definition", err.Error())
		return
	}
	p := client.ProjectPath(r.client.OrganizationID, m.Project.ValueString(), pipelineKind.collection)
	out, err := mutate(ctx, r.client, "POST", p, doc, "")
	if err != nil {
		report(d, err)
		return
	}
	var v record
	if out.StatusCode != 201 || out.Decode(&v) != nil || !validID(v.ID, "lpl") {
		report(d, errors.New("Lake did not return the new pipeline identity, check the catalog before retrying"))
		return
	}
	m.ID = types.StringValue(v.ID)
	m.OperationID = types.StringNull()
	if !savePending(ctx, s, m, d) {
		return
	}
	if err = r.validate(&v, m.base()); err != nil {
		report(d, err)
		return
	}
	if v.Name != name || v.ActiveVersion != nil || v.Status != "draft" {
		report(d, errors.New("Lake did not confirm the requested inactive draft"))
		return
	}
	if err = fill(ctx, r.client, m, &v, d); err != nil {
		report(d, err)
		return
	}
	d.Append(s.Set(ctx, m)...)
	d.Append(resp.Private.SetKey(ctx, draftContent, documentDigest(doc))...)
}

func readDraftResponse(out *client.Response, name string) (string, error) {
	if out.StatusCode != 200 {
		return "", errors.New("Lake did not return a draft")
	}
	tag := out.Header.Get("ETag")
	if len(out.Header.Values("ETag")) != 1 || !strongTag.MatchString(tag) {
		return "", errors.New("Lake omitted a single strong ETag, refusing to replace the draft")
	}
	found, err := definitionName(out.Body)
	if err != nil || found != name {
		return "", errors.New("Lake returned a malformed or mismatched draft")
	}
	return tag, nil
}

// Lake's draftDigest ignores node order. Hash the complete editable document
// as well, preserving array positions and exact number tokens while allowing
// object keys and whitespace to change. This also protects a saved plan
// created without a refresh after POST, which returns no draft ETag.
func documentDigest(doc []byte) []byte {
	v := jsontext.Value(bytes.Clone(doc))
	if v.Format(jsontext.ReorderRawObjects(true)) != nil {
		return nil
	}
	// Private state expects a JSON value.
	return fmt.Appendf(nil, `"%x"`, sha256.Sum256(v))
}

type draftState interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

// Check the reviewed editable document before replacing or deleting it.
// Metadata-only imports have no private precondition or readDefinition
// requirement until the user explicitly supplies a definition.
func (r *catalogResource) checkedDraft(ctx context.Context, m *pipelineModel, private draftState, writing bool, d *diag.Diagnostics) (string, []byte) {
	encoded, ds := private.GetKey(ctx, draftFence)
	d.Append(ds...)
	priorContent, ds := private.GetKey(ctx, draftContent)
	d.Append(ds...)
	var expected string
	if len(encoded) != 0 && (json.Unmarshal(encoded, &expected) != nil || !strongTag.MatchString(expected)) {
		d.AddError("Invalid draft precondition", "Refresh the resource before modifying this pipeline.")
	}
	if d.HasError() {
		return "", nil
	}
	if !writing && len(encoded) == 0 && len(priorContent) == 0 {
		if known(m.File) || known(m.Definition) {
			d.AddError("Missing draft precondition", "Refresh the managed definition before deleting this pipeline.")
		}
		return "", nil
	}
	current, err := r.client.Do(ctx, service, "GET", m.item(r.client, pipelineKind, "draft"), nil)
	if err != nil {
		report(d, err)
		return "", nil
	}
	tag, err := readDraftResponse(current, m.Name.ValueString())
	if err != nil {
		report(d, err)
		return "", nil
	}
	content := documentDigest(current.Body)
	if expected != "" && tag != expected || len(priorContent) > 0 && !bytes.Equal(priorContent, content) {
		report(d, errors.New("the draft changed after planning, refresh and review a new plan"))
		return "", nil
	}
	return tag, content
}

func (r *catalogResource) updateDraft(ctx context.Context, next, prior *pipelineModel, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	s, d := &resp.State, &resp.Diagnostics
	if !prior.Project.Equal(next.Project) {
		d.AddError("Pipeline project is immutable", "Use a separate draft for a different project.")
		return
	}
	next.OperationID = prior.OperationID
	noWrite := func() {
		next.pipelineFields = prior.pipelineFields
		d.Append(s.Set(ctx, next)...)
	}
	if !next.writes(prior) {
		if next.Definition.IsNull() && next.File.IsNull() {
			d.Append(resp.Private.SetKey(ctx, draftFence, nil)...)
			d.Append(resp.Private.SetKey(ctx, draftContent, nil)...)
		}
		noWrite()
		return
	}
	doc, name, err := next.document()
	if err != nil {
		d.AddError("Invalid pipeline definition", err.Error())
		return
	}
	if name != prior.Name.ValueString() {
		d.AddError("Pipeline name is immutable", "Create a separate pipeline to change its name.")
		return
	}
	tag, currentContent := r.checkedDraft(ctx, prior, req.Private, true, d)
	if d.HasError() {
		return
	}
	p := prior.item(r.client, pipelineKind, "draft")
	// Read the metadata AFTER the ETag. A change since the reviewed plan
	// must not inherit our approval just because we fetched a fresh tag.
	// A subsequent edit is fenced by the exact If-Match on the PUT.
	live, err := r.get(ctx, r.client, prior.base(), false)
	if err != nil {
		report(d, err)
		return
	}
	if !prior.matchesDraft(live) {
		report(d, errors.New("the draft changed after planning, refresh and review a new plan"))
		return
	}
	desired := documentDigest(doc)
	if len(desired) == 0 {
		report(d, errors.New("cannot validate the editable pipeline document"))
		return
	}
	if bytes.Equal(desired, currentContent) {
		d.Append(resp.Private.SetKey(ctx, draftContent, desired)...)
		encoded, _ := json.Marshal(tag)
		d.Append(resp.Private.SetKey(ctx, draftFence, encoded)...)
		noWrite()
		return
	}
	saved, err := mutate(ctx, r.client, "PUT", p, doc, tag)
	if err != nil {
		report(d, err)
		return
	}
	newTag, err := readDraftResponse(saved, name)
	if err != nil {
		report(d, err)
		return
	}
	if !bytes.Equal(desired, documentDigest(saved.Body)) {
		report(d, errors.New("Lake did not return the requested draft, refresh and compare the current definition"))
		return
	}
	updated, err := r.get(ctx, r.client, prior.base(), false)
	if err != nil {
		report(d, err)
		return
	}
	// The server computes the semantic digest. Check that its metadata
	// still describes our write before associating it with a local file.
	confirm, err := r.client.Do(ctx, service, "GET", p, nil)
	if err != nil {
		report(d, err)
		return
	}
	if latest, err := readDraftResponse(confirm, name); err != nil || latest != newTag || !bytes.Equal(desired, documentDigest(confirm.Body)) {
		report(d, errors.New("the draft changed during reconciliation, refresh and create a new plan"))
		return
	}
	encoded, _ := json.Marshal(newTag)
	d.Append(resp.Private.SetKey(ctx, draftFence, encoded)...)
	d.Append(resp.Private.SetKey(ctx, draftContent, desired)...)
	next.DraftDigest = types.StringNull()
	if err = fill(ctx, r.client, next, updated, d); err != nil {
		report(d, err)
		return
	}
	d.Append(s.Set(ctx, next)...)
}

// A CLI can recalculate a plan during apply. Carry the observed strong ETag
// with the refreshed state rather than re-authorizing a different base at
// apply time. This also covers node order, which the semantic digest ignores.
// Metadata-only imports and data sources never need definition access.
func (r *catalogResource) readDraftFence(ctx context.Context, m *pipelineModel, resp *resource.ReadResponse) {
	out, err := r.client.Do(ctx, service, "GET", m.item(r.client, pipelineKind, "draft"), nil)
	if err != nil {
		report(&resp.Diagnostics, err)
		return
	}
	tag, err := readDraftResponse(out, m.Name.ValueString())
	if err != nil {
		report(&resp.Diagnostics, err)
		return
	}
	old, ds := resp.Private.GetKey(ctx, draftContent)
	resp.Diagnostics.Append(ds...)
	current := documentDigest(out.Body)
	if len(old) > 0 && !bytes.Equal(old, current) {
		m.unlinkArtifact(&resp.Diagnostics)
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
	}
	encoded, _ := json.Marshal(tag)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, draftFence, encoded)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, draftContent, current)...)
}
