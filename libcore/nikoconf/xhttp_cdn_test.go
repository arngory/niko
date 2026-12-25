package nikoconf

import (
	"testing"

	"libcore/nikofmt"
)

// The check of a row reads the extra as the config does, whatever keys it has twice and of which types.
func TestThroughCDNAsTheConfig(t *testing.T) {
	for _, extra := range []string{
		``, `{}`, `no json`, `{"nikoCdn":true}`, `{"niko_cdn":true}`, `{"nikoCdn":"true"}`, `{"nikoCdn":1}`,
		`{"nikoCdn":true,"niko_cdn":"x"}`, `{"niko_cdn":"x","nikoCdn":true}`, `{"nikoCdn":true,"niko_cdn":false}`,
		`{"nikoCdn":false,"niko_cdn":true}`, `{"nikoCdn":true,"sessionPlacement":"header","session_placement":1}`,
		`{"seqPlacement":"path","seq_placement":"query"}`, `{"seqPlacement":"query","seq_placement":"path"}`,
	} {
		kind := "xhttp"
		bean := &nikofmt.StandardV2RayBean{Type: &kind, XhttpExtra: &extra}
		options, err := xhttpExtraOptions(extra)
		if through := err == nil && options["niko_cdn"] == true; bean.ThroughCDN() != through {
			t.Errorf("%s: the check says %v, the config %v", extra, !through, through)
		}
		moved := false
		for _, name := range []string{"session_placement", "seq_placement"} {
			place, there := options[name]
			moved = moved || there && place != "path"
		}
		if (bean.CDNProblem() != "") != moved {
			t.Errorf("%s: the check says %q, the config places it elsewhere: %v", extra, bean.CDNProblem(), moved)
		}
	}
}
