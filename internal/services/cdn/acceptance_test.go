package cdn_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

var factories = map[string]func() (tfprotov6.ProviderServer, error){"ezghcloud": providerserver.NewProtocol6WithError(provider.New("test")())}

// fixture is cdn-api over memory: a distribution is stored with cdn-api's defaults filled in, and a
// replace needs the ETag of the current version as If-Match.
type fixture struct {
	mu       sync.Mutex
	items    map[string]map[string]any // by slug
	versions map[string]int
	next     int
	calls    []string // METHOD If-Match=… of every write
	// stale makes the next PUTs that many 412s, each as if another write landed just before it
	// (ezghcloud_cdn_distribution_waf's, which only moves waf), applying change if set.
	stale  int
	change func(map[string]any)
	*httptest.Server
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{items: map[string]map[string]any{}, versions: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if strings.Contains(r.URL.Path, "/projects/") && !strings.Contains(r.URL.Path, "/distributions") {
		reply(200, map[string]any{"id": "prj"})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	slug := ""
	if parts[len(parts)-1] != "distributions" {
		slug = parts[len(parts)-1]
	}
	if r.Method != "GET" {
		f.calls = append(f.calls, r.Method+" If-Match="+r.Header.Get("If-Match"))
	}
	spec := func() (map[string]any, bool) {
		var in map[string]any
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			reply(400, map[string]any{"error": map[string]any{"code": "invalid_request", "message": "bad body"}})
			return nil, false
		}
		return in, true
	}
	etag := func(s string) { w.Header().Set("ETag", strconv.Quote(strconv.Itoa(f.versions[s]))) }
	switch {
	case r.Method == "POST":
		in, ok := spec()
		if !ok {
			return
		}
		f.next++
		s := fmt.Sprintf("cdn_%012d", f.next)
		in["id"], in["slug"], in["status"], in["defaultHostname"] = "uuid-"+s, s, "deploying", "d"+s[4:]+".ezghcdn.com"
		in["resourceName"] = "ezgh:us-west-1:org:prj:" + s
		f.items[s], f.versions[s] = in, 1
		etag(s)
		reply(201, in)
	case f.items[slug] == nil:
		reply(404, map[string]any{"error": map[string]any{"code": "not_found", "message": "Distribution not found"}})
	case r.Method == "GET":
		etag(slug)
		reply(200, f.items[slug])
	case r.Method == "PUT":
		if f.stale > 0 {
			f.stale--
			f.versions[slug]++
			if f.change != nil {
				f.change(f.items[slug])
			}
		}
		if r.Header.Get("If-Match") != strconv.Quote(strconv.Itoa(f.versions[slug])) {
			reply(412, map[string]any{"error": map[string]any{"code": "precondition_failed", "message": "The distribution changed since it was read"}})
			return
		}
		in, ok := spec()
		if !ok {
			return
		}
		for _, k := range []string{"id", "slug", "defaultHostname", "resourceName"} {
			in[k] = f.items[slug][k]
		}
		in["status"] = "deploying"
		f.items[slug] = in
		f.versions[slug]++
		etag(slug)
		reply(200, in)
	case r.Method == "DELETE":
		delete(f.items, slug)
		w.WriteHeader(204)
	}
}

func (f *fixture) provider() string {
	return fmt.Sprintf(`provider "ezghcloud" {
 api_token = "token"
 organization_id = "org"
 endpoints = { cdn = %[1]q, orgs = %[1]q }
}
`, f.URL)
}

func config(f *fixture, enabled bool, domains string) string {
	return f.provider() + fmt.Sprintf(`
resource "ezghcloud_cdn_distribution" "web" {
 project_id = "prj"
 name = "web"
 enabled = %t
 origin = { host = "origin.example.com", protocol = "http" }
%s
}
data "ezghcloud_cdn_distribution" "web" {
 project_id = "prj"
 id = ezghcloud_cdn_distribution.web.id
}
`, enabled, domains)
}

func TestAccCDNDistributionLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	domain := `domain {
 hostname = "www.example.com"
 certificate_id = "crt_2m9x0a7qpe4k"
}`
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			if len(f.items) != 0 {
				return fmt.Errorf("left %d distributions", len(f.items))
			}
			return nil
		},
		Steps: []resource.TestStep{
			{Config: config(f, true, ""), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "id", "cdn_000000000001"),
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "default_hostname", "d000000000001.ezghcdn.com"),
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "origin.port", "80"),
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "origin.host_header", "viewer"),
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "status", "deploying"),
				resource.TestCheckResourceAttr("data.ezghcloud_cdn_distribution.web", "origin.protocol", "http"))},
			{Config: config(f, false, domain), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "enabled", "false"),
				resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "domain.0.certificate_id", "crt_2m9x0a7qpe4k"),
				func(*terraform.State) error {
					// The replace is conditional on the ETag the create read.
					if got := f.calls[len(f.calls)-1]; got != `PUT If-Match="1"` {
						return fmt.Errorf("last write %s", got)
					}
					return nil
				})},
			{ResourceName: "ezghcloud_cdn_distribution.web", ImportState: true, ImportStateId: "org/prj/cdn_000000000001", ImportStateVerify: true},
		}})
}

// A WAF attached or detached between refresh and the update (ezghcloud_cdn_distribution_waf's
// replace bumps the ETag) is read again and the update retried once; a change to what this
// resource manages still stops it.
func TestAccCDNDistributionETagMovedByWAF(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config(f, true, "")},
		{PreConfig: func() { f.mu.Lock(); f.stale = 1; f.mu.Unlock() }, Config: config(f, false, ""), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "enabled", "false"),
			func(*terraform.State) error {
				if got := f.calls[len(f.calls)-2:]; got[0] != `PUT If-Match="1"` || got[1] != `PUT If-Match="2"` {
					return fmt.Errorf("writes %v", got)
				}
				return nil
			})},
		// Caching (managed here) turned on elsewhere between refresh and apply, with the WAF move:
		// the retry sees a change to what it manages and stops.
		{PreConfig: func() {
			f.mu.Lock()
			f.stale, f.change = 1, func(d map[string]any) {
				d["cache"] = map[string]any{"enabled": true, "defaultTtlSeconds": float64(60), "bypassCookies": []any{}}
			}
			f.mu.Unlock()
		}, Config: config(f, true, "domain {\n hostname = \"www.example.com\"\n certificate_id = \"crt_2m9x0a7qpe4k\"\n}"), ExpectError: regexp.MustCompile(`Distribution changed since refresh`)},
		{PreConfig: func() {
			f.mu.Lock()
			f.stale, f.change = 1, func(d map[string]any) { d["name"] = "renamed" }
			f.mu.Unlock()
		}, Config: config(f, true, ""), ExpectError: regexp.MustCompile(`Distribution changed since refresh`)},
	}})
}

// An origin or domain list built from other resources is unknown at plan: validation waits for it.
func TestAccCDNDistributionUnknownAtPlan(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: f.provider() + `
resource "terraform_data" "host" { input = "origin.example.com" }
resource "terraform_data" "domains" { input = ["www.example.com"] }
resource "ezghcloud_cdn_distribution" "web" {
 project_id = "prj"
 name = "web"
 origin = { host = terraform_data.host.output }
 dynamic "domain" {
  for_each = terraform_data.domains.output
  content {
   hostname = domain.value
   certificate_id = "crt_2m9x0a7qpe4k"
  }
 }
}
`, Check: resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "domain.0.hostname", "www.example.com")},
	}})
}

// What this resource doesn't manage (rewrites, sign-in), set elsewhere, survives its updates: each
// replace sends it back as last read. Caching it manages: turned on elsewhere and not in config,
// the update turns it off.
func TestAccCDNDistributionKeepsUnmanaged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const slug = "cdn_000000000001"
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config(f, true, "")},
		{PreConfig: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			d := f.items[slug]
			d["rewrites"] = []any{map[string]any{"pattern": "^/[^.]*$", "replacement": "/index.html"}}
			d["sso"] = map[string]any{"required": true, "applicationId": "app", "issuer": "https://login.example.com"}
			d["cache"] = map[string]any{"enabled": true, "defaultTtlSeconds": 60, "bypassCookies": []any{"wp-postpass_"}}
			f.versions[slug]++
		}, Config: config(f, false, ""), Check: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			d := f.items[slug]
			if d["enabled"] != false || d["rewrites"] == nil || fmt.Sprint(d["sso"]) != "map[required:true]" || d["cache"] != nil {
				return fmt.Errorf("the replace dropped what it doesn't manage: %v", d)
			}
			return nil
		}},
	}})
}

// Caching set in config is sent and reads back without a diff; taken out of config, it's off and
// left out of the replace.
func TestAccCDNDistributionCache(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	withCache := func(c string) string {
		return f.provider() + `
resource "ezghcloud_cdn_distribution" "web" {
 project_id = "prj"
 name = "web"
 origin = { host = "origin.example.com" }
` + c + `
}
`
	}
	sent := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if _, ok := f.items["cdn_000000000001"]["cache"]; ok != want {
				return fmt.Errorf("cache sent: %t", ok)
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: withCache(`cache = { enabled = true, bypass_cookies = ["wordpress_logged_in_", "wp-postpass_"] }`), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "cache.enabled", "true"),
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "cache.default_ttl_seconds", "0"),
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "cache.bypass_cookies.1", "wp-postpass_"),
			sent(true))},
		{Config: withCache(""), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "cache.enabled", "false"),
			resource.TestCheckResourceAttr("ezghcloud_cdn_distribution.web", "cache.bypass_cookies.#", "0"),
			sent(false))},
	}})
}
