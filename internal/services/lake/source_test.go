package lake

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestSourceScopeBeforeGrant(t *testing.T) {
	t.Parallel()
	scope := func(producer, selector, start, format string, fields, options map[string]string) bool {
		m := connectionModel{Selector: types.StringValue(selector), Start: types.StringValue(start), Format: types.StringValue(format)}
		m.Producer = types.StringValue(producer)
		m.ResourceID = types.StringValue(producerPrefix[producer] + "_123456789abc")
		m.Name = types.StringValue("orders")
		m.Fields, _ = types.MapValueFrom(t.Context(), types.StringType, fields)
		m.Options, _ = types.MapValueFrom(t.Context(), types.StringType, options)
		var d diag.Diagnostics
		_, _, ok := m.validate(t.Context(), true, &d)
		return ok
	}
	for _, prefix := range []string{"/orders/", "orders/./", "orders/../", "orders\\raw", "orders[0]/", "ezgh-lake/", "ezgh-lake/private", "ezgh-"} {
		if scope("objects", prefix, "futureOnly", "parquet", map[string]string{"id": "long"}, nil) {
			t.Errorf("accepted nonliteral or reserved object prefix %q", prefix)
		}
	}
	fields := map[string]string{"id": "long", "message": "string", "at": "timestamptz"}
	for _, tc := range []struct {
		start, format string
		options       map[string]string
		ok            bool
	}{
		{"earliestRetained", "json", nil, true},
		{"latest", "keyedJson", nil, false},
		{"latest", "keyedJson", map[string]string{"keyField": "id", "tombstones": "delete", "timestampField": "at", "header.topic": "message"}, true},
		{"latest", "keyedJson", map[string]string{"keyField": "missing"}, false},
		{"latest", "json", map[string]string{"timestampField": "message"}, false},
		{"latest", "json", map[string]string{"keyField": "at"}, false},
		{"latest", "json", map[string]string{"header.tenant": "id"}, false},
		{"latest", "json", map[string]string{"keyField": "message", "header.tenant": "message"}, false},
		{"latest", "json", map[string]string{"valueField": "message"}, false},
		{"latest", "text", map[string]string{"valueField": "message"}, false},
		{"latest", "text", map[string]string{"keyField": "id", "timestampField": "at"}, true},
		{"timestamp", "text", map[string]string{"timestamp": "2026-10-10T12:00:00.000Z", "keyField": "id", "timestampField": "at", "valueField": "message"}, true},
		{"offsets", "json", map[string]string{"offsets": `{"0":"10","1":"0"}`}, true},
		{"offsets", "json", map[string]string{"offsets": `{"0":"1","0":"2"}`}, false},
		{"offsets", "json", map[string]string{"offsets": `{"2147483648":"0"}`}, false},
		{"offsets", "json", map[string]string{"offsets": `{"1":"9223372036854775808"}`}, false},
	} {
		if scope("hostedqueues", "order-events", tc.start, tc.format, fields, tc.options) != tc.ok {
			t.Errorf("Kafka %s %s %v: wanted valid=%t", tc.start, tc.format, tc.options, tc.ok)
		}
	}
}
