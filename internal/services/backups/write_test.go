package backups

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// serve is an API whose clients wait 50 ms, or slow for the routes that may take long.
func serve(t *testing.T, slow time.Duration, h http.HandlerFunc) *client.Client {
	t.Helper()
	oldSlow, oldPause := slowTimeout, retryPause
	slowTimeout, retryPause = slow, time.Millisecond
	s := httptest.NewServer(h)
	t.Cleanup(func() { s.Close(); slowTimeout, retryPause = oldSlow, oldPause })
	return client.New(client.Config{OrganizationID: "org_test", Endpoints: map[string]string{service: s.URL}, HTTPClient: &http.Client{Timeout: 50 * time.Millisecond}})
}

func TestSlowWritesOutliveTheDefaultTimeout(t *testing.T) {
	if slowTimeout <= 120*time.Second {
		t.Fatal("the API may take 120 s")
	}
	calls := 0
	c := serve(t, 10*time.Second, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{}`)
	})
	if _, err := write(context.Background(), c.WithTimeout(slowTimeout), "PATCH", "/v1/x", nil); err != nil || calls != 1 {
		t.Fatalf("%d calls: %v", calls, err)
	}
	if _, err := c.Do(context.Background(), service, "DELETE", "/v1/x", nil); !unanswered(err) {
		t.Fatalf("other calls keep the default timeout: %v", err)
	}
}

func TestWriteResendsWithTheSameKey(t *testing.T) {
	keys := []string{}
	c := serve(t, 10*time.Second, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		switch len(keys) {
		case 1:
			panic(http.ErrAbortHandler)
		case 6:
			_, _ = io.WriteString(w, `{}`)
		default: // still working on the first, for longer than three tries
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"error":{"code":"idempotency_in_progress","message":"Busy."}}`)
		}
	})
	if _, err := write(context.Background(), c, "PATCH", "/v1/x", nil); err != nil || len(keys) != 6 {
		t.Fatalf("%d calls: %v", len(keys), err)
	}
	for _, k := range keys {
		if k == "" || k != keys[0] {
			t.Fatal(keys)
		}
	}
	// A refusal is final.
	n := 0
	c = serve(t, 10*time.Second, func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.WriteHeader(409)
		_, _ = io.WriteString(w, `{"error":{"code":"vault_unreachable","message":"No."}}`)
	})
	if _, err := write(context.Background(), c, "PATCH", "/v1/x", nil); unanswered(err) || err == nil || n != 1 {
		t.Fatalf("%d calls: %v", n, err)
	}
}

func TestVaultReadStorageTier(t *testing.T) {
	for _, tc := range []struct {
		name, view, prior, want string
		invalid                 bool
	}{
		{"legacy managed", `{"kind":"ezgh"}`, "", "standard", false},
		{"legacy bucket", `{"kind":"s3","s3":{"bucket":"b"}}`, "", "", false},
		{"managed import", `{"kind":"ezgh","storageTier":"economy"}`, "", "economy", false},
		{"managed null", `{"kind":"ezgh","storageTier":null}`, "", "", true},
		{"unknown", `{"kind":"ezgh","storageTier":"archive"}`, "", "", true},
		{"tier on external bucket", `{"kind":"s3","s3":{"bucket":"b"},"storageTier":"standard"}`, "", "", true},
		{"unconfirmed economy", `{"kind":"ezgh","storageTier":"standard"}`, "economy", "economy", true},
		{"missing economy", `{"kind":"ezgh"}`, "economy", "economy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v vaultView
			if err := json.Unmarshal([]byte(tc.view), &v); err != nil {
				t.Fatal(err)
			}
			m := vaultModel{ID: types.StringValue("bkv_vvvvvvvvvvvv"), ProjectID: types.StringValue("prj_test")}
			if tc.prior != "" {
				m.StorageTier = types.StringValue(tc.prior)
			}
			err := m.fromAPI(t.Context(), v, "org_test")
			if (err != nil) != tc.invalid || m.StorageTier.ValueString() != tc.want || m.StorageTier.IsNull() != (tc.want == "") {
				t.Fatalf("tier = %s, error = %v", m.StorageTier, err)
			}
		})
	}
}

// What a change really did is read back when its answer never came.
func TestLostChangesAreReadBack(t *testing.T) {
	const vault = `{"slug":"bkv_vvvvvvvvvvvv","name":"new","status":"available","kind":"s3","tags":{},"s3":{"endpoint":"e","region":"r","bucket":"b","accessKeyId":"AKIA2"},"protection":{"minimumRetentionDays":30}}`
	const plan = `{"slug":"bkp_pppppppppppp","name":"new","tags":{},"selection":{"resources":["vol_b","vol_a"]},"schedule":{"cron":"0 3 * * *","timeZone":"UTC"},"retention":{"days":7}}`
	ctx := context.Background()
	c := serve(t, 10*time.Second, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/plans/") {
			_, _ = io.WriteString(w, plan)
			return
		}
		_, _ = io.WriteString(w, vault)
	})
	r := &vaultResource{client: c}
	model := func(name, key string, days int64) vaultModel {
		return vaultModel{ID: types.StringValue("bkv_vvvvvvvvvvvv"), ProjectID: types.StringValue("prj_test"), Name: types.StringValue(name), Tags: mapValue(ctx, nil),
			S3: &s3Model{AccessKeyID: types.StringValue(key)}, MinimumRetentionDays: types.Int64Value(days)}
	}
	for name, x := range map[string]struct {
		to, from vaultModel
		field    string
		want     bool
	}{
		"name applied":            {model("new", "AKIA2", 30), model("old", "AKIA2", 30), "name", true},
		"name not applied":        {model("newer", "AKIA2", 30), model("new", "AKIA2", 30), "name", false},
		"key ID applied":          {model("new", "AKIA2", 30), model("new", "AKIA1", 30), "s3", true},
		"only the secret changed": {model("new", "AKIA2", 30), model("new", "AKIA2", 30), "s3", false},
		"protection applied":      {model("new", "AKIA2", 30), model("new", "AKIA2", 7), "minimumRetentionDays", true},
		"protection not applied":  {model("new", "AKIA2", 60), model("new", "AKIA2", 30), "minimumRetentionDays", false},
	} {
		if got := r.applied(ctx, x.to, x.from, map[string]any{x.field: nil}); got != x.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	out, err := c.Do(ctx, service, "GET", "/plans/bkp_pppppppppppp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !(planModel{}).applied(ctx, out, "org_test", map[string]any{"name": "new", "selection": map[string]any{"resources": []string{"vol_a", "vol_b"}}, "retention": retentionView{Days: 7}, "restoreTest": nil}) {
		t.Error("the plan has every field of the change")
	}
	if (planModel{}).applied(ctx, out, "org_test", map[string]any{"name": "new", "retention": retentionView{Days: 14}}) {
		t.Error("the plan's retention didn't change")
	}
}
