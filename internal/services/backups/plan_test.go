package backups

import (
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

func TestPlanWarnsAboutWhatItMayNotBackUp(t *testing.T) {
	var d diag.Diagnostics
	warnRefused(&d, &client.Response{Body: []byte(`{"slug":"bkp_a","refusedChildren":[]}`)})
	if len(d) != 0 {
		t.Fatal(d)
	}
	warnRefused(&d, &client.Response{Body: []byte(`{"slug":"bkp_a","refusedChildren":[{"id":"vol_c","type":"blockstore.volume","parentId":"kcl_a","code":"not_found","message":"No."}]}`)})
	if d.WarningsCount() != 1 || !strings.Contains(d[0].Detail(), "vol_c (blockstore.volume), which kcl_a depends on: No. (not_found)") {
		t.Fatal(d)
	}
}
