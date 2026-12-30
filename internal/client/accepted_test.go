package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyedDeleteReplaysLostResponse(t *testing.T) {
	var mu sync.Mutex
	var key string
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			key = r.Header.Get("Idempotency-Key")
		}
		if r.Method != "DELETE" || key == "" || r.Header.Get("Idempotency-Key") != key {
			t.Error("expected the same keyed delete on every attempt")
		}
		w.Header().Set("Retry-After", "0")
		switch calls {
		case 1:
			// The server accepted the withdrawal but its response was cut short.
			w.Header().Set("Content-Length", "256")
			w.WriteHeader(202)
			fmt.Fprint(w, `{"id":`)
		case 2:
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":{"code":"idempotency_in_progress"}}`)
		case 3:
			w.WriteHeader(503)
		case 4:
			w.WriteHeader(202)
			fmt.Fprint(w, `{"id":"01990000-0000-7000-8000-000000000001","type":"UnsharePrivateZone","status":"queued","target":{"id":"share","type":"PrivateZone","resourceName":"ezgh::org:prj:pzn_aaaaaaaaaaaa"}}`)
		default:
			t.Error("unexpected retry")
		}
	}))
	defer server.Close()
	c := New(Config{Endpoints: map[string]string{"dns": server.URL}})
	response, err := c.DeleteWithKey(t.Context(), "dns", "/shares/prj_aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if op, err := response.Accepted(); err != nil || op.Slug() != "pzn_aaaaaaaaaaaa" {
		t.Fatalf("wrong replay result %v, %v", op, err)
	}
}

func TestDeleteRetryEligibility(t *testing.T) {
	for _, tc := range []struct {
		code  string
		keyed bool
		retry bool
	}{
		{"rate_limited", true, true},
		{"rate_limited", false, false},
		{"quota_exceeded", true, false},
	} {
		t.Run(fmt.Sprintf("%s/keyed=%t", tc.code, tc.keyed), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(429)
					fmt.Fprintf(w, `{"error":{"code":%q}}`, tc.code)
					return
				}
				w.WriteHeader(204)
			}))
			defer server.Close()
			c := New(Config{Endpoints: map[string]string{"dns": server.URL}})
			var err error
			if tc.keyed {
				_, err = c.DeleteWithKey(t.Context(), "dns", "/private-zones/example")
			} else {
				_, err = c.Do(t.Context(), "dns", "DELETE", "/example", nil)
			}
			if n := calls.Load(); tc.retry && (n != 2 || err != nil) || !tc.retry && (n != 1 || err == nil) {
				t.Fatalf("unexpected retry decision: %d calls, err=%v", n, err)
			}
		})
	}
}

func TestWaitAcceptedIdentityAndRetryAfter(t *testing.T) {
	const id = "01990000-0000-7000-8000-000000000001"
	const target = "ezgh:us-west-1:org_test:prj_test:pza_000000000001"
	body := func(status, resource string) string {
		return fmt.Sprintf(`{"id":%q,"type":"AssociatePrivateZone","status":%q,"target":{"id":"raw-id","type":"PrivateZoneAssociation","resourceName":%q},"error":{"code":"refused"}}`, id, status, resource)
	}
	for _, tc := range []struct{ retry, reply, want string }{
		{"0", body("succeeded", target), ""},
		{"0", body("failed", target), "refused"},
		{"0", body("cancelled", target), "cancelled"},
		{"0", body("succeeded", target+"x"), "target changed"},
		{"0", strings.Replace(body("succeeded", target), id, "other", 1), "target changed"},
		{"0", strings.Replace(body("succeeded", target), "AssociatePrivateZone", "DeletePrivateZoneAssociation", 1), "type or target changed"},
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
