package cdn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func model() distributionModel {
	return distributionModel{Name: types.StringValue("web"), Description: types.StringNull(), Enabled: types.BoolValue(true),
		Tags:   types.MapValueMust(types.StringType, map[string]attr.Value{"team": types.StringValue("web")}),
		Origin: &origin{Host: types.StringValue("origin.example.com"), Protocol: types.StringValue("https"), Port: types.Int64Value(443), HostHeader: types.StringValue("viewer")}}
}

func errorsOf(d diag.Diagnostics) string {
	var out []string
	for _, e := range d.Errors() {
		out = append(out, e.Summary()+": "+e.Detail())
	}
	return strings.Join(out, "\n")
}

func TestValidateAtPlan(t *testing.T) {
	if d := validate(model()); d.HasError() {
		t.Fatal(errorsOf(d))
	}
	cases := map[string]func(*distributionModel){
		"protocol":    func(m *distributionModel) { m.Origin.Protocol = types.StringValue("ftp") },
		"host_header": func(m *distributionModel) { m.Origin.HostHeader = types.StringValue("client") },
		"port":        func(m *distributionModel) { m.Origin.Port = types.Int64Value(70000) },
		"11 domains": func(m *distributionModel) {
			for i := range 11 {
				m.Domains = append(m.Domains, domain{Hostname: types.StringValue(string(rune('a'+i)) + ".example.com"), CertificateID: types.StringValue("crt_2m9x0a7qpe4k")})
			}
		},
		"uppercase hostname": func(m *distributionModel) {
			m.Domains = []domain{{Hostname: types.StringValue("WWW.example.com"), CertificateID: types.StringValue("crt_2m9x0a7qpe4k")}}
		},
		"duplicate hostname": func(m *distributionModel) {
			d := domain{Hostname: types.StringValue("www.example.com"), CertificateID: types.StringValue("crt_2m9x0a7qpe4k")}
			m.Domains = []domain{d, d}
		},
		"name with spaces": func(m *distributionModel) { m.Name = types.StringValue("web ") },
		"certificate": func(m *distributionModel) {
			m.Domains = []domain{{Hostname: types.StringValue("www.example.com"), CertificateID: types.StringValue("lbr_2m9x0a7qpe4k")}}
		},
	}
	for name, change := range cases {
		m := model()
		change(&m)
		if !validate(m).HasError() {
			t.Errorf("%s: no error at plan", name)
		}
	}
	// Unknown values (from other resources) wait for apply.
	m := model()
	m.Origin.Protocol = types.StringUnknown()
	m.Domains = []domain{{Hostname: types.StringUnknown(), CertificateID: types.StringUnknown()}}
	if d := validate(m); d.HasError() {
		t.Error(errorsOf(d))
	}
	// Ten is the limit, not over it.
	m = model()
	for i := range 10 {
		m.Domains = append(m.Domains, domain{Hostname: types.StringValue(string(rune('a'+i)) + ".example.com"), CertificateID: types.StringValue("crt_2m9x0a7qpe4k")})
	}
	if d := validate(m); d.HasError() {
		t.Error(errorsOf(d))
	}
}

// The body is the whole spec, every field present, so a replace resets nothing by leaving it out.
// The body never has waf: left out, cdn-api keeps the WAF ezghcloud_cdn_distribution_waf attached.
func TestBodyIsTheWholeSpec(t *testing.T) {
	m := model()
	var d diag.Diagnostics
	got, _ := json.Marshal(m.body(context.Background(), &d))
	want := `{"description":null,"domains":[],"enabled":true,"name":"web","origin":{"host":"origin.example.com","hostHeader":"viewer","port":443,"protocol":"https"},"tags":{"team":"web"}}`
	if d.HasError() || string(got) != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

func TestSchema(t *testing.T) {
	var sr resource.SchemaResponse
	(&distributionResource{}).Schema(context.Background(), resource.SchemaRequest{}, &sr)
	for _, name := range []string{"id", "default_hostname", "status", "resource_name"} {
		if a := sr.Schema.Attributes[name]; !a.IsComputed() || a.IsOptional() || a.IsRequired() {
			t.Errorf("%s isn't computed only", name)
		}
	}
	if _, ok := sr.Schema.Blocks["domain"]; !ok {
		t.Error("no domain block")
	}
}

// State from before the carry was kept has none: the replace starts from a fresh read, its carry and
// its ETag. A carry in state (even an empty one) is used as it is, without a read.
func TestLastReadWithoutCarry(t *testing.T) {
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		w.Header().Set("ETag", `"7"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"slug":"cdn_2m9x0a7qpe4k","rewrites":[{"pattern":"^/a$","replacement":"/b"}],"sso":{"required":true},"cache":{"enabled":true,"defaultTtlSeconds":60,"bypassCookies":[]}}`))
	}))
	defer srv.Close()
	r := &distributionResource{client: client.New(client.Config{Token: "t", OrganizationID: "org", Endpoints: map[string]string{"cdn": srv.URL}})}
	ctx := context.Background()
	kept, etag, err := r.lastRead(ctx, "/v1/organizations/org/projects/prj/distributions/cdn_2m9x0a7qpe4k", nil, []byte(`"3"`))
	if err != nil || etag != `"7"` || reads != 1 || kept["rewrites"] == nil || kept["sso"] == nil || kept["cache"] == nil {
		t.Fatalf("without a carry: %v %q %d %v", kept, etag, reads, err)
	}
	kept, etag, err = r.lastRead(ctx, "/x", []byte(`{}`), []byte(`"3"`))
	if err != nil || etag != `"3"` || reads != 1 || len(kept) != 0 {
		t.Errorf("with an empty carry: %v %q %d %v", kept, etag, reads, err)
	}
}
