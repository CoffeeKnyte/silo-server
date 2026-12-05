package playback

import (
	"math"
	"strconv"
)

// summaryStallMsToLearnV3 is the stall time a plan summary must report before
// the server learns a limit from it: one long stall's worth (the client
// controller's LONG_STALL_MS), so a few short hiccups over a whole film teach
// nothing.
const summaryStallMsToLearnV3 = 6000

// summaryMinLimitKbpsV3 is the lowest limit a summary teaches. Below it the
// client controller has no lower rung either.
const summaryMinLimitKbpsV3 = 100

// maxSummaryValueV3 bounds every number a summary reports, as the stall-ratio
// metric does: a week in milliseconds is larger than any real reading.
const maxSummaryValueV3 = 7 * 24 * 60 * 60 * 1000

// LearnedLimitFromPlanSummaryV3 is the learned limit a plan_summary teaches
// when the client's own controller did not lower quality, or 0 and false.
//
// A client lowers on its trigger (two stalls within two minutes or one long
// stall) and the replan teaches the limit. Stalls spread over a play, a stall
// during the start, or a prompt nobody answered never reach that replan, so
// the device starts its next play at the same quality on the same link. The
// summary sent when the plan stops still shows them; this reads it.
//
// It learns only when all of these hold:
//   - the plan was delivered as the file's own bytes (direct play or a
//     progressive remux). The server's output never paces those, so a stall
//     is the link's. An HLS remux or transcode can be paced by the server.
//   - the viewer left buffering on `always`. `ask` and `never` mean the
//     viewer decides.
//   - the client took no action of its own: `none`, `timed_out` (a prompt
//     went unanswered) or `cant_lower`. After `lowered` or `accepted` its
//     replan already taught a limit; after `kept` or `restored` the viewer
//     chose this quality.
//   - the plan stalled for at least summaryStallMsToLearnV3 in total.
//   - the media measurably arrived more slowly than its delivered bitrate.
//     That rules out a stall the device caused.
//
// The limit is what a lowering would have sent: the lower of the step-down
// estimate, 70% of the delivered bitrate, and the measured throughput.
func LearnedLimitFromPlanSummaryV3(delivery string, diagnostics map[string]string) (int, bool) {
	switch DeliveryV3(delivery) {
	case DeliveryOriginalHTTPV3, DeliveryRemuxProgressiveV3:
	default:
		return 0, false
	}
	if diagnostics["buffering_mode"] != "always" {
		return 0, false
	}
	switch diagnostics["buffering_action"] {
	case bufferingActionNone, "timed_out", "cant_lower":
	default:
		return 0, false
	}
	stalledMs, ok := summaryNumberV3(diagnostics["stall_total_ms"])
	if !ok || stalledMs < summaryStallMsToLearnV3 {
		return 0, false
	}
	delivered, ok := summaryNumberV3(diagnostics["delivered_kbps"])
	if !ok {
		return 0, false
	}
	throughput, ok := summaryNumberV3(diagnostics["throughput_kbps"])
	if !ok || throughput <= 0 || throughput >= delivered {
		return 0, false
	}
	limit := min(delivered*7/10, throughput)
	if limit < summaryMinLimitKbpsV3 {
		return 0, false
	}
	return limit, true
}

// summaryNumberV3 reads a non-negative summary number. Browsers report
// fractions, so the value is parsed as a float and floored.
func summaryNumberV3(value string) (int, bool) {
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || n < 0 || n > maxSummaryValueV3 {
		return 0, false
	}
	return int(n), true
}
