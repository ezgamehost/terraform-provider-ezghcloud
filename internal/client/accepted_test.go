package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWaitAcceptedIdentityAndRetryAfter(t *testing.T) {
	const id = "01990000-0000-7000-8000-000000000001"
	const target = "ezgh:us-west-1:org_test:prj_test:pza_000000000001"
	body := func(status, resource string) string {
		return fmt.Sprintf(`{"id":%q,"status":%q,"target":{"id":"raw-id","type":"PrivateZoneAssociation","resourceName":%q},"error":{"code":"refused"}}`, id, status, resource)
	}
	for _, tc := range []struct{ retry, reply, want string }{
		{"0", body("succeeded", target), ""},
		{"0", body("failed", target), "refused"},
		{"0", body("cancelled", target), "cancelled"},
		{"0", body("succeeded", target+"x"), "target changed"},
		{"0", strings.Replace(body("succeeded", target), id, "other", 1), "target changed"},
		{"0", body("bad", target), "unknown operation status"},
		{"8", "", "timeout"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.reply == "" || r.Method != "GET" || r.URL.Path != "/v1/organizations/org_test/operations/"+id {
					t.Errorf("unexpected poll %s %s", r.Method, r.URL)
				}
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer server.Close()
			c := New(Config{OrganizationID: "org_test", Endpoints: map[string]string{"network": server.URL}})
			res := Response{StatusCode: 202, Header: http.Header{"Retry-After": {tc.retry}, "Location": {"https://elsewhere.invalid/"}}, Body: []byte(body("queued", target))}
			op, err := res.Accepted()
			if err != nil || op.Slug() != "pza_000000000001" {
				t.Fatal(op, err)
			}
			ctx := t.Context()
			if tc.want == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			}
			err = c.WaitAccepted(ctx, "network", op)
			if tc.want == "timeout" {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("ignored Retry-After: %v", err)
				}
			} else if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
