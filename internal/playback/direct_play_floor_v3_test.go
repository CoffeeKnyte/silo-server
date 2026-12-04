package playback

import (
	"cmp"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// A 1080p H.264 source at 6.5 Mbps: under the floor, with its video just
// over the 1080p ladder rung's 6 Mbps and the rest left for audio.
func floorFixtureFileV3() *models.MediaFile {
	return &models.MediaFile{
		ID: 42, FilePath: "/media/episode.mkv", Container: "mkv", CodecVideo: "h264", CodecAudio: "aac",
		Resolution: "1080p", Bitrate: 6_500, AudioChannels: 2,
		VideoTracks: []models.VideoTrack{{Codec: "h264", Profile: "High", Level: 41, Width: 1920, Height: 1080, FrameRate: "24000/1001", Bitrate: 6_300, BitDepth: 8, VideoRange: "SDR", ColorRange: "tv"}},
		AudioTracks: []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo"}},
	}
}

func floorRequestV3() StartRequestV3 {
	req := validStartRequestV3()
	req.QualityPreference = "auto"
	req.Capabilities.CodecsVideo = []string{"h264"}
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
		Codec: "h264", Profiles: []string{"high"}, Levels: []int{41}, BitDepths: []int{8},
		MaxWidth: 3840, MaxHeight: 2160, MaxFrameRate: 60, MaxBitrateKbps: 80_000, Hardware: true,
	}}
	return req
}

func floorPlanInputV3(req StartRequestV3, file *models.MediaFile) PlannerInputV3 {
	return PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: testTransformationRegistryV3(),
	}
}

func intPtrV3(v int) *int { return &v }

// Every reduction that trades picture for bitrate must yield to the floor:
// link signals (the cap, a measured estimate) and rungs the client asked for
// alike. Bitrate is never a reason to re-encode a source this small, and the
// link was already carrying 6.5 Mbps when it delivered the bytes this decision
// is about.
func TestPlanPlaybackV3DirectPlayFloorOverridesQualityReductions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*StartRequestV3)
		wantWas string
	}{
		{name: "cap", mutate: func(r *StartRequestV3) { r.BandwidthCapKbps = intPtrV3(6_000) }, wantWas: decisionReasonBandwidthCapV3},
		{name: "estimate", mutate: func(r *StartRequestV3) { r.BandwidthEstimateKbps = intPtrV3(5_000) }, wantWas: qualityReasonBandwidthLimitV3},
		{name: "plain rung", mutate: func(r *StartRequestV3) { r.QualityPreference = "720p" }, wantWas: qualityReasonFixedRungV3},
		{name: "compound rung", mutate: func(r *StartRequestV3) { r.QualityPreference = "1080p-low" }, wantWas: qualityReasonFixedRungV3},
		// Most profiles store "1080p" as a migrated default, so this is the
		// shape the majority of capped plays arrive in.
		{name: "cap behind a resolution at the source's", mutate: func(r *StartRequestV3) {
			r.QualityPreference = "1080p"
			r.BandwidthCapKbps = intPtrV3(6_000)
		}, wantWas: decisionReasonBandwidthCapV3},
		// quality_bandwidth_cap is reached the other way: the viewer pinned the
		// original ladder and the cap outranked it. Still an automatic
		// reduction — nothing here is a rung anybody chose.
		{name: "cap over a pinned original", mutate: func(r *StartRequestV3) {
			r.QualityPreference = "original"
			r.BandwidthCapKbps = intPtrV3(6_000)
		}, wantWas: decisionReasonBandwidthCapV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := floorFixtureFileV3()
			req := floorRequestV3()
			tc.mutate(&req)

			// Establish that this really is a reduction the floor has to
			// override, and that it is the reason the floor allowlists.
			source := SourceDescriptorFromFileV3(file, 0)
			if quality := ResolveQualityPolicyV3(req, source); !quality.RequiresTranscode || quality.Reason != tc.wantWas {
				t.Fatalf("quality policy = %#v, want a transcode for reason %q", quality, tc.wantWas)
			}

			result := PlanPlaybackV3(floorPlanInputV3(req, file))
			if result.Plan == nil {
				t.Fatalf("no plan: %s", ExplainPlannerResultV3(result))
			}
			if result.PlayMethod == PlayTranscode {
				t.Fatalf("source under the floor was re-encoded: %s", ExplainPlannerResultV3(result))
			}
		})
	}
}

// The floor overrides a quality decision, never a capability one. A client that
// declares a maximum resolution below the source is stating a device fact, and
// handing it the source anyway is a black screen rather than a degraded picture.
//
// The second case is the one a reason-string guard gets wrong: with both a
// device ceiling and a bandwidth signal in play the bandwidth clause overwrites
// Reason, so the plan reads "quality_bandwidth_limit" while the binding
// constraint is the device. 452 of 717 sampled attempts carry a cap and 91
// declare max_resolution 1080p, so the overlap is the common case, not a corner.
func TestPlanPlaybackV3DirectPlayFloorNeverOverridesADeviceCeiling(t *testing.T) {
	// A 4K source under the floor is still possible: an efficient HEVC or
	// H.264 encode can sit at or below 12 Mbps.
	file := floorFixtureFileV3()
	file.Resolution = "2160p"
	file.VideoTracks[0].Width, file.VideoTracks[0].Height = 3840, 2160

	for _, tc := range []struct {
		name       string
		mutate     func(*StartRequestV3)
		wantReason string
	}{
		{name: "device ceiling alone", mutate: func(*StartRequestV3) {}, wantReason: qualityReasonDeviceLimitV3},
		{name: "device ceiling behind a bandwidth signal", mutate: func(r *StartRequestV3) { r.BandwidthEstimateKbps = intPtrV3(5_000) }, wantReason: qualityReasonBandwidthLimitV3},
		// Rungs now yield to the floor too, so the rung paths must carry the
		// device ceiling as well — the compound one resolves separately.
		{name: "device ceiling behind a plain rung", mutate: func(r *StartRequestV3) { r.QualityPreference = "1080p" }, wantReason: qualityReasonFixedRungV3},
		{name: "device ceiling behind a compound rung", mutate: func(r *StartRequestV3) { r.QualityPreference = "1080p-low" }, wantReason: qualityReasonFixedRungV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := floorRequestV3()
			req.Capabilities.MaxResolution = "1080p"
			tc.mutate(&req)

			source := SourceDescriptorFromFileV3(file, 0)
			quality := ResolveQualityPolicyV3(req, source)
			if quality.Reason != tc.wantReason {
				t.Fatalf("quality reason = %q, want %q — the guard this test defends is keyed on the wrong thing", quality.Reason, tc.wantReason)
			}

			result := PlanPlaybackV3(floorPlanInputV3(req, file))
			if result.Plan == nil {
				t.Fatalf("no plan: %s", ExplainPlannerResultV3(result))
			}
			if result.PlayMethod != PlayTranscode {
				t.Fatalf("a 1080p-max client was handed a 4K source: %s", ExplainPlannerResultV3(result))
			}
		})
	}
}

// The loop guard. A copy route that failed for this file is never offered
// again, and once every copy route has failed the transcode still fits the
// link's cap rather than re-encoding at the source's bitrate for a link that
// asked for less.
func TestPlanPlaybackV3DirectPlayFloorNeverReoffersAFailedRoute(t *testing.T) {
	file := floorFixtureFileV3()
	req := floorRequestV3()
	req.BandwidthCapKbps = intPtrV3(6_000)
	outputID := req.ClientPlaybackContext.Output.OutputContextID

	input := floorPlanInputV3(req, file)
	seen := map[string]bool{}
	for step := 0; step < 8; step++ {
		result := PlanPlaybackV3(input)
		if result.Plan == nil {
			t.Fatalf("step %d: no plan: %s", step, ExplainPlannerResultV3(result))
		}
		key := PlanAttemptKeyV3(*result.Plan, outputID, nil)
		if seen[key] {
			t.Fatalf("step %d: a route that already failed was offered again: %s", step, ExplainPlannerResultV3(result))
		}
		seen[key] = true
		if result.PlayMethod == PlayTranscode {
			if step == 0 {
				t.Fatalf("baseline should not transcode: %s", ExplainPlannerResultV3(result))
			}
			if got := result.Plan.EffectiveRecipe.BitrateKbps; got == nil || *got > 6_000 {
				t.Fatalf("copy routes exhausted, but the transcode ignores the 6,000 kbps cap: %s", ExplainPlannerResultV3(result))
			}
			return
		}
		input.AttemptedKeys = append(input.AttemptedKeys, key)
	}
	t.Fatal("copy routes never ran out")
}

// A replan that moves to a cheaper version carries the attempt keys of the file
// it is leaving. Those belong to another file, so they must not cost the copy
// its floor: re-encoding the copy is exactly what moving to it was meant to
// avoid.
func TestPlanPlaybackV3DirectPlayFloorSurvivesASwitchToACopy(t *testing.T) {
	req := floorRequestV3()
	req.BandwidthCapKbps = intPtrV3(6_000)
	outputID := req.ClientPlaybackContext.Output.OutputContextID

	original := floorFixtureFileV3()
	original.ID, original.FilePath, original.Bitrate = 7, "/media/original.mkv", 25_000
	original.VideoTracks[0].Bitrate = 24_000
	failed := PlanPlaybackV3(floorPlanInputV3(req, original))
	if failed.Plan == nil || failed.PlayMethod != PlayTranscode {
		t.Fatalf("an over-floor original under a 6,000 kbps cap should transcode: %s", ExplainPlannerResultV3(failed))
	}

	copyFile := floorFixtureFileV3()
	input := floorPlanInputV3(req, copyFile)
	input.RequestedFile = original
	input.AttemptedKeys = []string{PlanAttemptKeyV3(*failed.Plan, outputID, nil)}
	result := PlanPlaybackV3(input)
	if result.Plan == nil {
		t.Fatalf("no plan: %s", ExplainPlannerResultV3(result))
	}
	if result.PlayMethod == PlayTranscode {
		t.Fatalf("switched to a copy under the floor and re-encoded it anyway: %s", ExplainPlannerResultV3(result))
	}
}

// A 10-bit H.264 source under the floor keeps its bitrate transcode even on a
// client that declares High 10 decode: High 10 decodes in software on most
// devices, so the floor covers only 8-bit H.264.
func TestPlanPlaybackV3DirectPlayFloorSkipsTenBitH264(t *testing.T) {
	file := floorFixtureFileV3()
	file.VideoTracks[0].Profile, file.VideoTracks[0].BitDepth, file.VideoTracks[0].PixelFormat = "High 10", 10, "yuv420p10le"
	req := floorRequestV3()
	req.Capabilities.VideoDecode[0].Profiles = []string{"high", "high10"}
	req.Capabilities.VideoDecode[0].BitDepths = []int{8, 10}
	req.BandwidthCapKbps = intPtrV3(4_000)

	result := PlanPlaybackV3(floorPlanInputV3(req, file))
	if result.Plan == nil {
		t.Fatalf("no plan: %s", ExplainPlannerResultV3(result))
	}
	if result.PlayMethod != PlayTranscode {
		t.Fatalf("10-bit H.264 under the floor was not reduced: %s", ExplainPlannerResultV3(result))
	}
}

// The predicate's own edges. Bounds are inclusive at the floor, an unmeasured
// bitrate fails closed rather than reading as "small", and only the two broadly
// decodable codecs qualify — a codec the client cannot decode is not made
// playable by being small. H.264 qualifies only at a known 8 bits.
func TestSourceBelowDirectPlayFloor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		codec string
		depth int
		kbps  int
		want  bool
	}{
		{name: "h264 well under", codec: "h264", depth: 8, kbps: 6_500, want: true},
		{name: "h264 exactly at the floor", codec: "h264", depth: 8, kbps: 12_000, want: true},
		{name: "h264 one kbps over", codec: "h264", depth: 8, kbps: 12_001, want: false},
		{name: "hevc under", codec: "hevc", depth: 8, kbps: 5_000, want: true},
		{name: "hevc spelled h265", codec: "h265", depth: 8, kbps: 5_000, want: true},
		{name: "h264 spelled avc", codec: "avc", depth: 8, kbps: 5_000, want: true},
		{name: "unmeasured bitrate", codec: "h264", depth: 8, kbps: 0, want: false},
		{name: "negative bitrate", codec: "h264", depth: 8, kbps: -1, want: false},
		{name: "vc1 under the floor", codec: "vc1", depth: 8, kbps: 5_000, want: false},
		{name: "mpeg4 under the floor", codec: "mpeg4", depth: 8, kbps: 1_500, want: false},
		{name: "no codec", codec: "", depth: 8, kbps: 5_000, want: false},
		{name: "h264 high 10", codec: "h264", depth: 10, kbps: 5_000, want: false},
		{name: "h264 unknown depth", codec: "h264", depth: 0, kbps: 5_000, want: false},
		{name: "hevc main 10", codec: "hevc", depth: 10, kbps: 5_000, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SourceBelowDirectPlayFloor(tc.codec, tc.depth, tc.kbps); got != tc.want {
				t.Fatalf("SourceBelowDirectPlayFloor(%q, %d, %d) = %v, want %v", tc.codec, tc.depth, tc.kbps, got, tc.want)
			}
		})
	}
}

// The soft floor keeps a 30 Mbps source as it is against Auto's estimates and
// default-sized client caps, and yields to a stall, a data-saving cap, a menu
// pick and a binding administrator cap.
func TestPlanPlaybackV3SoftDirectPlayFloor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		bitrate   int
		mutate    func(*StartRequestV3)
		serverCap int
		encodes   bool
	}{
		{name: "probe estimate", mutate: func(r *StartRequestV3) {
			r.BandwidthEstimateKbps, r.BandwidthEstimateSource = intPtrV3(10_000), BandwidthEstimateProbeV3
		}},
		{name: "app default cap", mutate: func(r *StartRequestV3) { r.BandwidthCapKbps = intPtrV3(10_000) }},
		{name: "stored resolution default", mutate: func(r *StartRequestV3) {
			r.QualityPreference, r.BandwidthCapKbps = "1080p", intPtrV3(20_000)
		}},
		{name: "observed rebuffer", encodes: true, mutate: func(r *StartRequestV3) {
			r.BandwidthEstimateKbps, r.BandwidthEstimateSource = intPtrV3(10_000), BandwidthEstimateObservedRebufferV3
		}},
		{name: "data-saving cap", encodes: true, mutate: func(r *StartRequestV3) { r.BandwidthCapKbps = intPtrV3(6_000) }},
		{name: "menu pick", encodes: true, mutate: func(r *StartRequestV3) { r.QualityPreference = "1080p-low" }},
		{name: "binding administrator cap", serverCap: 20_000, encodes: true, mutate: func(*StartRequestV3) {}},
		{name: "source above the soft floor", bitrate: 45_000, encodes: true, mutate: func(r *StartRequestV3) {
			r.BandwidthEstimateKbps, r.BandwidthEstimateSource = intPtrV3(10_000), BandwidthEstimateProbeV3
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := floorFixtureFileV3()
			file.Bitrate = cmp.Or(tc.bitrate, 30_000)
			file.VideoTracks[0].Bitrate = file.Bitrate - 200
			req := floorRequestV3()
			tc.mutate(&req)
			input := floorPlanInputV3(req, file)
			input.ServerBitrateCapKbps = tc.serverCap
			result := PlanPlaybackV3(input)
			if result.Plan == nil {
				t.Fatalf("no plan: %s", ExplainPlannerResultV3(result))
			}
			if got := result.PlayMethod == PlayTranscode; got != tc.encodes {
				t.Fatalf("transcode = %t, want %t: %s", got, tc.encodes, ExplainPlannerResultV3(result))
			}
		})
	}
}
