package waf

import (
	"encoding/json"
	"testing"
)

// A distribution's caching goes back on the WAF's replace unless it's the defaults (or absent, from
// a cdn-api before caching), which leaving it out means.
func TestSpecCarriesCache(t *testing.T) {
	t.Parallel()
	read := func(cache string) map[string]json.RawMessage {
		var raw map[string]json.RawMessage
		doc := `{"name":"web","origin":{"host":"o.example.com","port":443,"protocol":"https","hostHeader":"viewer"}` + cache + `}`
		if err := json.Unmarshal([]byte(doc), &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for cache, want := range map[string]string{
		`,"cache":{"enabled":true,"defaultTtlSeconds":60,"bypassCookies":["wp-postpass_"]}`: `{"bypassCookies":["wp-postpass_"],"defaultTtlSeconds":60,"enabled":true}`,
		`,"cache":{"enabled":false,"defaultTtlSeconds":0,"bypassCookies":[]}`:               ``,
		``: ``,
	} {
		body, err := spec(read(cache))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if c, ok := body["cache"]; ok {
			b, _ := json.Marshal(c)
			got = string(b)
		}
		if got != want {
			t.Errorf("%s: sent %q, want %q", cache, got, want)
		}
	}
}
