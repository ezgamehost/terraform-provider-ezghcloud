package validate

import "testing"

func TestProjectID(t *testing.T) {
	for _, tc := range []struct {
		id string
		ok bool
	}{
		{"prj_a0b2c4d6e8f0", true},
		{"01990000-0000-7000-8000-000000000001", true},
		{"pzn_a0b2c4d6e8f0", false},
		{"prj_abcdefghijkl/other", false},
		{"prj_abc", false},
		{"..", false},
		{"", false},
	} {
		if got := ProjectID(tc.id); got != tc.ok {
			t.Errorf("ProjectID(%q) = %t", tc.id, got)
		}
	}
}
