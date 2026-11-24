package playback

import "testing"

func bitratePolicyFixtureV3() PlannerInputV3 {
	file := detailedFixtureFileV3()
	file.Resolution = "1080p"
	// Above directPlayFloorKbpsV3, so the server cap, not the floor, decides.
	file.Bitrate = 16_000
	file.VideoTracks[0].Width = 1920
	file.VideoTracks[0].Height = 1080
	file.VideoTracks[0].Bitrate = 15_800
	file.VideoTracks[0].BitDepth = 8
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{Codec: "hevc", Profiles: []string{"main 10"}, Levels: []int{153}, BitDepths: []int{8}, MaxWidth: 1920, MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 20_000, Hardware: true}}
	return PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()}
}

// The direct-play floor outranks the server cap: a source small enough that a
// re-encode does not pay for itself is delivered as it is even over the limit.
func TestServerBitrateCapYieldsToDirectPlayFloor(t *testing.T) {
	input := bitratePolicyFixtureV3()
	input.EffectiveFile.Bitrate = 6_500
	input.EffectiveFile.VideoTracks[0].Bitrate = 6_300
	input.ServerBitrateCapKbps = 4_000
	result := PlanPlaybackV3(input)
	if result.Plan == nil || result.PlayMethod == PlayTranscode {
		t.Fatalf("expected the floor to preserve the source: %s", ExplainPlannerResultV3(result))
	}
	if !hasDegradationWarningV3(result.Plan.DegradationWarnings, warningQualityReductionBelowFloorV3) {
		t.Fatalf("missing below-floor warning: %+v", result.Plan.DegradationWarnings)
	}
}

// Audio the client cannot take does not cost an under-floor source its video:
// the audio-converting remux runs even over the server limit, and only once
// every such remux has been attempted does a transcode within the limit follow.
// An HLS remux that only the floor admitted, and that has no AAC converter,
// must not turn that transcode into a terminal.
func TestServerBitrateCapYieldsToDirectPlayFloorWithAudioConversion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*PlannerInputV3)
	}{
		{name: "every remux executable", mutate: func(*PlannerInputV3) {}},
		{name: "HLS remux cannot convert audio", mutate: func(input *PlannerInputV3) {
			input.HLSRemuxRegistry = func() *TransformationRegistryV3 { return NewTransformationRegistryV3(nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := bitratePolicyFixtureV3()
			input.EffectiveFile.Bitrate = 6_500
			input.EffectiveFile.VideoTracks[0].Bitrate = 6_300
			input.EffectiveFile.CodecAudio, input.EffectiveFile.AudioTracks[0].Codec = "dts", "dts"
			input.EffectiveFile.AudioChannels, input.EffectiveFile.AudioTracks[0].Channels, input.EffectiveFile.AudioTracks[0].Layout = 6, 6, "5.1"
			input.ServerBitrateCapKbps = 4_000
			tc.mutate(&input)
			planUntilBudgetedTranscodeV3(t, input)
		})
	}
}

func planUntilBudgetedTranscodeV3(t *testing.T, input PlannerInputV3) {
	t.Helper()
	outputID := input.Request.ClientPlaybackContext.Output.OutputContextID
	for step := range 8 {
		result := PlanPlaybackV3(input)
		if result.Plan == nil {
			t.Fatalf("step %d: no plan: %s", step, ExplainPlannerResultV3(result))
		}
		if result.PlayMethod == PlayTranscode {
			if step == 0 {
				t.Fatalf("re-encoded an under-floor source to convert its audio: %s", ExplainPlannerResultV3(result))
			}
			if result.TargetBitrateKbps+result.TargetAudioBitrateKbps > 4_000 {
				t.Fatalf("remuxes exhausted, but the transcode ignores the server limit: %d + %d", result.TargetBitrateKbps, result.TargetAudioBitrateKbps)
			}
			return
		}
		if result.PlayMethod != PlayRemux || !result.TranscodeAudio || result.TargetAudioCodec != "aac" ||
			!hasDegradationWarningV3(result.Plan.DegradationWarnings, warningQualityReductionBelowFloorV3) {
			t.Fatalf("step %d: expected an audio-converting remux under the floor: %s", step, ExplainPlannerResultV3(result))
		}
		input.AttemptedKeys = append(input.AttemptedKeys, PlanAttemptKeyV3(*result.Plan, outputID, nil))
	}
	t.Fatal("audio-converting remuxes never ran out")
}

// TestServerBitrateCapPolicy covers the server bitrate cap on the fixture's
// 1080p SDR source: whether the source total fits, which cap binds, the
// audio reserve, and the fail-closed terminals.
func TestServerBitrateCapPolicy(t *testing.T) {
	clientCap := func(kbps int) func(*PlannerInputV3) {
		return func(input *PlannerInputV3) { input.Request.BandwidthCapKbps = &kbps }
	}
	sourceBitrates := func(total, video int) func(*PlannerInputV3) {
		return func(input *PlannerInputV3) {
			input.EffectiveFile.Bitrate = total
			input.EffectiveFile.VideoTracks[0].Bitrate = video
		}
	}
	surround := func(input *PlannerInputV3) {
		input.EffectiveFile.AudioChannels, input.EffectiveFile.AudioTracks[0].Channels, input.EffectiveFile.AudioTracks[0].Layout = 6, 6, "5.1"
	}
	tests := []struct {
		name      string
		cap       int
		mutate    []func(*PlannerInputV3)
		method    PlayMethod // checked when set
		maxTotal  int        // video+audio target ceiling when set
		channels  int        // AAC output channels when set
		terminal  string
		retryable bool
	}{
		{name: "direct plays a source within the limit", cap: 20_000, method: PlayDirect},
		{name: "transcodes and budgets audio", cap: 4_000, method: PlayTranscode, maxTotal: 3_800},
		// The client's lower cap wins over the server cap.
		{name: "lower client cap is honored", cap: 4_000, mutate: []func(*PlannerInputV3){clientCap(2_000)}, maxTotal: 1_900},
		// Sources here sit above the direct-play floor, which the cap does not override.
		{name: "counts audio in the source total", cap: 14_000, mutate: []func(*PlannerInputV3){sourceBitrates(14_200, 13_900)}, method: PlayTranscode, maxTotal: 13_300},
		{name: "keeps 5.1 when its share allows", cap: 4_000, mutate: []func(*PlannerInputV3){surround}, channels: 6},
		// 142 kbps over six channels sounds worse than stereo.
		{name: "downmixes 5.1 under a low limit", cap: 600, mutate: []func(*PlannerInputV3){surround}, maxTotal: 570, channels: 2},
		{name: "unknown source total requires transcode", cap: 14_000, mutate: []func(*PlannerInputV3){sourceBitrates(0, 13_900)}, method: PlayTranscode},
		{name: "lower client cap against the source total", cap: 14_000, mutate: []func(*PlannerInputV3){sourceBitrates(13_300, 12_800), clientCap(13_000)}, method: PlayTranscode, maxTotal: 12_350},
		{name: "fails closed without transcode", cap: 4_000, mutate: []func(*PlannerInputV3){func(input *PlannerInputV3) {
			delete(input.Request.ClientPlaybackContext.Deliveries, DeliveryClassHLSV3)
		}}, terminal: TerminalBitratePolicyUnavailableV3},
		{name: "too low fails closed", cap: 100, terminal: TerminalBitratePolicyUnavailableV3},
		{name: "keeps a transient blocker retryable", cap: 4_000, mutate: []func(*PlannerInputV3){func(input *PlannerInputV3) {
			input.HLSVideoRegistry = func() *TransformationRegistryV3 { return NewTransformationRegistryV3(nil) }
		}}, terminal: TerminalBitratePolicyUnavailableV3, retryable: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := bitratePolicyFixtureV3()
			input.ServerBitrateCapKbps = tt.cap
			for _, mutate := range tt.mutate {
				mutate(&input)
			}
			result := PlanPlaybackV3(input)
			if tt.terminal != "" {
				if result.Terminal == nil || result.Terminal.Reason != tt.terminal || tt.retryable && !result.Terminal.Retryable {
					t.Fatalf("expected %s terminal (retryable %v): %s", tt.terminal, tt.retryable, ExplainPlannerResultV3(result))
				}
				return
			}
			if result.Plan == nil || tt.method != "" && result.PlayMethod != tt.method {
				t.Fatalf("expected %s: %s", tt.method, ExplainPlannerResultV3(result))
			}
			if tt.maxTotal > 0 && result.TargetBitrateKbps+result.TargetAudioBitrateKbps > tt.maxTotal {
				t.Fatalf("video/audio targets exceed reserved cap %d: %d + %d", tt.maxTotal, result.TargetBitrateKbps, result.TargetAudioBitrateKbps)
			}
			if tt.channels > 0 && (result.TargetAudioChannels != tt.channels || optionalValueV3(result.Plan.EffectiveRecipe.AudioChannels) != tt.channels) {
				t.Fatalf("AAC channels = %d (recipe %s) at %d kbps, want %d", result.TargetAudioChannels, optionalIntV3(result.Plan.EffectiveRecipe.AudioChannels), result.TargetAudioBitrateKbps, tt.channels)
			}
		})
	}
}
