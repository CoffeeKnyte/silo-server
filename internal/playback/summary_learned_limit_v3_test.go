package playback

import (
	"maps"
	"testing"
)

func TestLearnedLimitFromPlanSummaryV3(t *testing.T) {
	stalled := map[string]string{
		"buffering_mode": "always", "buffering_action": "none",
		"stall_count": "4", "stall_total_ms": "34942", "delivered_kbps": "33843", "throughput_kbps": "10248",
	}
	with := func(key, value string) map[string]string {
		d := maps.Clone(stalled)
		d[key] = value
		return d
	}
	cases := []struct {
		name        string
		delivery    DeliveryV3
		diagnostics map[string]string
		want        int
	}{
		{"direct play stalled on a slow link learns the throughput", DeliveryOriginalHTTPV3, stalled, 10248},
		{"a progressive remux is not paced by the server", DeliveryRemuxProgressiveV3, stalled, 10248},
		{"the step-down estimate caps a throughput close to the bitrate", DeliveryOriginalHTTPV3, with("throughput_kbps", "31000"), 23690},
		{"browser fractions parse", DeliveryOriginalHTTPV3, with("stall_total_ms", "6000.5"), 10248},
		{"an unanswered prompt still learns", DeliveryOriginalHTTPV3, with("buffering_action", "timed_out"), 10248},
		{"an HLS transcode may be paced by the server", DeliveryTranscodeHLSV3, stalled, 0},
		{"an HLS remux may be paced by the server", DeliveryRemuxHLSV3, stalled, 0},
		{"an unknown delivery learns nothing", "", stalled, 0},
		{"the client's own lowering already taught a limit", DeliveryOriginalHTTPV3, with("buffering_action", "lowered"), 0},
		{"the viewer kept this quality", DeliveryOriginalHTTPV3, with("buffering_action", "kept"), 0},
		{"the viewer restored this quality", DeliveryOriginalHTTPV3, with("buffering_action", "restored"), 0},
		{"ask mode leaves it to the viewer", DeliveryOriginalHTTPV3, with("buffering_mode", "ask"), 0},
		{"never mode leaves it to the viewer", DeliveryOriginalHTTPV3, with("buffering_mode", "never"), 0},
		{"short stalls teach nothing", DeliveryOriginalHTTPV3, with("stall_total_ms", "5999"), 0},
		{"media that arrived fast enough is the device's stall", DeliveryOriginalHTTPV3, with("throughput_kbps", "33843"), 0},
		{"no throughput is no evidence", DeliveryOriginalHTTPV3, with("throughput_kbps", ""), 0},
		{"no delivered bitrate is no evidence", DeliveryOriginalHTTPV3, with("delivered_kbps", ""), 0},
		{"a limit under the lowest rung is not learned", DeliveryOriginalHTTPV3, with("throughput_kbps", "99"), 0},
	}
	for _, c := range cases {
		got, ok := LearnedLimitFromPlanSummaryV3(string(c.delivery), c.diagnostics)
		if got != c.want || ok != (c.want > 0) {
			t.Errorf("%s: got %d %v, want %d", c.name, got, ok, c.want)
		}
	}
}
