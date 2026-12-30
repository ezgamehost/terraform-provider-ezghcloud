package dns_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

const (
	dnsOrg         = "org_000000000001"
	dnsOwner       = "prj_000000000001"
	dnsRecipient   = "prj_000000000002"
	dnsZone        = "pzn_000000000001"
	dnsAssoc       = "pza_000000000001"
	dnsVPC         = "vpc_000000000001"
	dnsBase        = "/v1/organizations/" + dnsOrg
	dnsOwnerPath   = dnsBase + "/projects/" + dnsOwner
	dnsVPCPath     = dnsBase + "/projects/" + dnsRecipient
	dnsZonePath    = dnsOwnerPath + "/private-zones/" + dnsZone
	dnsOp          = "01990000-0000-7000-8000-000000000001"
	dnsTarget      = "ezgh:us-west-1:" + dnsOrg + ":" + dnsRecipient + ":" + dnsAssoc
	dnsOwnerTarget = "ezgh::" + dnsOrg + ":" + dnsOwner + ":" + dnsZone
)

type privateFixture struct {
	t                            *testing.T
	mu                           sync.Mutex
	zone, share, assoc, conflict bool
	revision                     int
	records                      []map[string]any
	waiting                      string
	target                       string
}

func (f *privateFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Request-Id") == "" || (r.Method == "POST" || r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, dnsZonePath)) != (r.Header.Get("Idempotency-Key") != "") {
		f.t.Errorf("missing standard headers on %s %s", r.Method, r.URL.Path)
	}
	w.Header().Set("Content-Type", "application/json")
	send := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	missing := func() {
		send(404, map[string]any{"error": map[string]any{"code": "not_found", "message": "Not found"}})
	}
	page := func(key string, items any) {
		if r.URL.Query().Get("cursor") == "" {
			send(200, map[string]any{key: []any{}, "nextCursor": "first/second+=="})
			return
		}
		if r.URL.Query().Get("cursor") != "first/second+==" {
			f.t.Errorf("corrupt signed cursor %q", r.URL.RawQuery)
		}
		send(200, map[string]any{key: items, "nextCursor": nil})
	}
	var body map[string]any
	if r.Method == "POST" {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Error(err)
		}
	}
	rev := strconv.Itoa(f.revision)
	tag := `"` + dnsZone + "-" + rev + `"`
	zone := map[string]any{"slug": dnsZone, "domain": "corp.example", "tags": map[string]string{"team": "ops"}, "resourceName": dnsOwnerTarget, "status": "active", "deliveryStatus": "applied", "recordSetCount": len(f.records), "revision": rev}
	share := map[string]any{"project": dnsRecipient, "status": "active", "createdAt": "2026-12-30T12:00:00.000Z"}
	assoc := map[string]any{"slug": dnsAssoc, "vpc": dnsVPC, "privateZone": dnsZone, "domain": "corp.example", "region": "us-west-1", "resourceName": dnsTarget, "status": "active", "revision": rev}
	operation := func(status string, code int) {
		w.Header().Set("Location", dnsBase+"/operations/"+dnsOp)
		w.Header().Set("Retry-After", "0")
		targetType, opType := "PrivateZoneAssociation", "AssociatePrivateZone"
		switch f.waiting {
		case "delete":
			opType = "DeletePrivateZoneAssociation"
		case "revoke":
			targetType, opType = "PrivateZone", "UnsharePrivateZone"
		}
		send(code, map[string]any{"id": dnsOp, "type": opType, "status": status, "target": map[string]any{"id": "01990000-0000-7000-8000-000000000002", "type": targetType, "resourceName": f.target}})
	}
	start := func(action, target string) {
		if f.waiting != "" {
			f.t.Errorf("unpolled operation %q", f.waiting)
		}
		f.waiting, f.target = action, target
		operation("queued", 202)
	}
	switch r.Method + " " + r.URL.Path {
	case "POST " + dnsOwnerPath + "/private-zones":
		if f.zone || body["domain"] != "corp.example" || body["tags"].(map[string]any)["team"] != "ops" {
			f.t.Errorf("bad zone create %#v", body)
		}
		f.zone = true
		send(201, zone)
	case "GET " + dnsZonePath:
		if !f.zone {
			missing()
			return
		}
		send(200, zone)
	case "GET " + dnsOwnerPath + "/private-zones":
		items := []any{}
		if f.zone {
			items = append(items, zone)
		}
		page("privateZones", items)
	case "DELETE " + dnsZonePath:
		if f.share || f.assoc || len(f.records) != 1 {
			f.t.Errorf("deleted zone with live managed children")
		}
		f.zone = false
		w.WriteHeader(204)
	case "GET " + dnsZonePath + "/records":
		w.Header().Set("ETag", tag)
		page("records", f.records)
	case "POST " + dnsZonePath + "/records/changes":
		if r.Header.Get("If-Match") != tag || f.conflict {
			f.conflict = false
			f.revision++
			send(412, map[string]any{"error": map[string]any{"code": "precondition_failed", "message": "Revision changed"}})
			return
		}
		changes := body["changes"].([]any)
		if len(body) != 1 || len(changes) != 1 {
			f.t.Error("expected one record mutation")
		}
		ch := changes[0].(map[string]any)
		if ch["name"] == "unmanaged" {
			f.t.Error("changed an unmanaged record")
		}
		f.records = slices.DeleteFunc(f.records, func(s map[string]any) bool { return s["name"] == ch["name"] && s["type"] == ch["type"] })
		if ch["action"] == "upsert" {
			if len(ch) != 5 {
				f.t.Errorf("unexpected upsert %v", ch)
			}
			delete(ch, "action")
			f.records = append(f.records, ch)
		} else if ch["action"] != "delete" || len(ch) != 3 {
			f.t.Errorf("unexpected delete %v", ch)
		}
		f.revision++
		send(200, map[string]any{"revision": strconv.Itoa(f.revision), "deliveryStatus": "pending"})
	case "POST " + dnsZonePath + "/shares":
		if body["project"] != dnsRecipient || len(body) != 1 {
			f.t.Errorf("unexpected share: %v", body)
		}
		f.share = true
		send(201, share)
	case "GET " + dnsZonePath + "/shares":
		items := []any{}
		if f.share {
			items = append(items, share)
		}
		page("shares", items)
	case "DELETE " + dnsZonePath + "/shares/" + dnsRecipient:
		if f.assoc {
			f.t.Error("withdrew a live association")
		}
		start("revoke", dnsOwnerTarget)
	case "GET " + dnsVPCPath + "/shared-private-zones":
		items := []any{}
		if f.share {
			items = append(items, map[string]any{"privateZone": dnsZone, "domain": "corp.example", "ownerProject": dnsOwner})
		}
		page("privateZones", items)
	case "POST " + dnsVPCPath + "/vpcs/" + dnsVPC + "/private-zone-associations":
		if f.assoc || !f.share || body["privateZone"] != dnsZone || len(body) != 1 {
			f.t.Errorf("unexpected association: %v", body)
		}
		start("create", dnsTarget)
	case "GET " + dnsVPCPath + "/private-zone-associations/" + dnsAssoc:
		if !f.assoc {
			missing()
			return
		}
		send(200, assoc)
	case "DELETE " + dnsVPCPath + "/private-zone-associations/" + dnsAssoc:
		start("delete", dnsTarget)
	case "GET " + dnsBase + "/operations/" + dnsOp:
		switch f.waiting {
		case "create":
			f.assoc = true
		case "delete":
			f.assoc = false
		case "revoke":
			f.share = false
		default:
			f.t.Error("unexpected operation poll")
		}
		operation("succeeded", 200)
		f.waiting = ""
	case "GET " + dnsVPCPath + "/network-interfaces/eni_000000000001":
		send(200, map[string]any{"slug": "eni_000000000001", "vpc": dnsVPC, "privateDnsName": "eni-000000000001.vpc-000000000001.us-west-1.ezgh.internal", "instanceDnsName": "ins-000000000001.vpc-000000000001.us-west-1.ezgh.internal"})
	case "GET " + dnsVPCPath + "/load-balancers/lbr_000000000001":
		send(200, map[string]any{"slug": "lbr_000000000001", "scheme": "internal", "vpc": dnsVPC, "privateDnsName": "lbr-000000000001.vpc-000000000001.us-west-1.ezgh.internal"})
	case "GET " + dnsVPCPath + "/load-balancers/lbr_000000000002":
		send(200, map[string]any{"slug": "lbr_000000000002", "scheme": "internet", "vpc": dnsVPC})
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		missing()
	}
}

func TestAccPrivateDNS(t *testing.T) {
	t.Parallel()
	f := &privateFixture{t: t, revision: 1, conflict: true, records: []map[string]any{{"name": "unmanaged", "type": "A", "ttl": 60, "values": []string{"10.0.0.7"}}}}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	defer server.Close()
	config := func(ttl int) string {
		return fmt.Sprintf(`
provider "ezghcloud" {
  api_token = "fixture"
  organization_id = "org_000000000001"
  endpoints = { dns = %[1]q, network = %[1]q, lb = %[1]q, orgs = %[1]q }
}
resource "ezghcloud_dns_private_zone" "zone" {
  project_id = "prj_000000000001"
  domain = "corp.example"
  tags = { team = "ops" }
}
resource "ezghcloud_dns_private_record_set" "db" {
  project_id = "prj_000000000001"
  zone_id = ezghcloud_dns_private_zone.zone.id
  name = "db"
  type = "A"
  ttl = %[2]d
  values = ["10.0.0.9", "10.0.0.8"]
}
resource "ezghcloud_dns_private_record_set" "apex" {
  project_id = "prj_000000000001"
  zone_id = ezghcloud_dns_private_zone.zone.id
  name = "@"
  type = "TXT"
  values = ["test"]
}
resource "ezghcloud_dns_private_zone_share" "share" {
  project_id = "prj_000000000001"
  zone_id = ezghcloud_dns_private_zone.zone.id
  recipient_project_id = "prj_000000000002"
}
data "ezghcloud_dns_private_zone" "owned" {
  project_id = "prj_000000000001"
  domain = ezghcloud_dns_private_zone.zone.domain
  depends_on = [ezghcloud_dns_private_record_set.apex, ezghcloud_dns_private_record_set.db]
}
data "ezghcloud_dns_shared_private_zone" "shared" {
  project_id = "prj_000000000002"
  id = ezghcloud_dns_private_zone_share.share.zone_id
}
resource "ezghcloud_vpc_private_zone_association" "vpc" {
  project_id = "prj_000000000002"
  vpc_id = "vpc_000000000001"
  private_zone_id = data.ezghcloud_dns_shared_private_zone.shared.id
  depends_on = [ezghcloud_dns_private_record_set.apex, ezghcloud_dns_private_record_set.db]
}
data "ezghcloud_network_interface" "nic" {
  project_id = "prj_000000000002"
  id = "eni_000000000001"
}
data "ezghcloud_load_balancer" "lb" {
  project_id = "prj_000000000002"
  id = "lbr_000000000001"
}
data "ezghcloud_load_balancer" "old" {
  project_id = "prj_000000000002"
  id = "lbr_000000000002"
}
`, server.URL, ttl)
	}
	const scope = dnsOrg + "/" + dnsOwner + "/"
	steps := []resource.TestStep{
		{Config: config(5), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("ezghcloud_dns_private_zone.zone", "id", dnsZone),
			resource.TestCheckResourceAttr("ezghcloud_dns_private_record_set.db", "ttl", "5"),
			resource.TestCheckResourceAttr("ezghcloud_dns_private_record_set.apex", "ttl", "60"),
			resource.TestCheckResourceAttr("ezghcloud_dns_private_zone_share.share", "status", "active"),
			resource.TestCheckResourceAttr("data.ezghcloud_dns_private_zone.owned", "record_set_count", "3"),
			resource.TestCheckResourceAttr("data.ezghcloud_dns_shared_private_zone.shared", "owner_project_id", dnsOwner),
			resource.TestCheckResourceAttr("ezghcloud_vpc_private_zone_association.vpc", "id", dnsAssoc),
			resource.TestCheckResourceAttr("ezghcloud_vpc_private_zone_association.vpc", "status", "active"),
			resource.TestCheckResourceAttr("data.ezghcloud_network_interface.nic", "instance_dns_name", "ins-000000000001.vpc-000000000001.us-west-1.ezgh.internal"),
			resource.TestCheckResourceAttr("data.ezghcloud_network_interface.nic", "private_dns_name", "eni-000000000001.vpc-000000000001.us-west-1.ezgh.internal"),
			resource.TestCheckResourceAttr("data.ezghcloud_load_balancer.lb", "private_dns_name", "lbr-000000000001.vpc-000000000001.us-west-1.ezgh.internal"),
			resource.TestCheckNoResourceAttr("data.ezghcloud_load_balancer.old", "private_dns_name"))},
		{Config: config(86400), Check: resource.TestCheckResourceAttr("ezghcloud_dns_private_record_set.db", "ttl", "86400")},
		// Refresh the zone after the dependent record update. Its accepted
		// revision changes after Terraform has read the parent in that apply.
		{Config: config(86400), Check: resource.TestCheckResourceAttr("ezghcloud_dns_private_zone.zone", "revision", "5")},
		{Config: config(86400), PlanOnly: true},
	}
	for _, imp := range []struct{ address, id string }{
		{"dns_private_zone.zone", scope + dnsZone},
		{"dns_private_record_set.db", scope + dnsZone + "/db/A"},
		{"dns_private_zone_share.share", scope + dnsZone + "/" + dnsRecipient},
		{"vpc_private_zone_association.vpc", dnsOrg + "/" + dnsRecipient + "/" + dnsAssoc},
	} {
		ignore := []string{}
		if strings.HasPrefix(imp.address, "vpc_") {
			ignore = []string{"operation_id"}
		}
		steps = append(steps, resource.TestStep{ResourceName: "ezghcloud_" + imp.address, ImportState: true, ImportStateId: imp.id, ImportStateVerify: true, ImportStateVerifyIgnore: ignore})
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: steps})
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.zone || f.share || f.assoc || f.waiting != "" || len(f.records) != 1 || f.records[0]["name"] != "unmanaged" {
		t.Error("incomplete teardown or foreign record removed")
	}
}
