package playback

import "github.com/Silo-Server/silo-server/internal/models"

// directPlayFloorKbpsV3 is the file bitrate at or below which an 8-bit H.264
// or an HEVC source is never re-encoded to lower its bitrate. 12 Mbps covers typical
// 1080p web releases, whose re-encode to a ladder rung spends a GPU slot to
// send a worse picture. It is deliberately a constant: a setting would make
// "small sources are never re-encoded for bitrate" a property of stored state.
// Both the native planner and jellycompat compare it with FloorBitrateKbps.
const directPlayFloorKbpsV3 = 12_000

// softDirectPlayFloorKbpsV3 extends the floor up to 40 Mbps for Auto, where
// bandwidth estimates and client caps undershoot what most links carry: a
// re-encode of such a source spends a GPU slot and rarely stops a stall.
// Unlike the hard floor it yields to evidence and to explicit choices
// (softFloorAppliesV3): a stall on this connection, a data-saving client cap,
// a quality the viewer picked from the menu, and an administrator's stream cap.
// jellycompat has no stall signal, so it keeps the hard floor only.
const softDirectPlayFloorKbpsV3 = 40_000

// softFloorMinClientCapKbpsV3 separates a client's data-saving cap from an app
// default. Clients send their cellular and Data Saver quality as
// bandwidth_cap_kbps (metered is ignored), and those run lower; 10 Mbps and
// above are defaults the soft floor overrides, as Auto's estimates.
const softFloorMinClientCapKbpsV3 = 10_000

// FloorBitrateKbps is the rate compared with the floor: the whole file's
// stored bitrate, which is what crosses the network (an 11 Mbps video with
// TrueHD is a 16 Mbps file). An unknown rate is 0.
func FloorBitrateKbps(fileBitrate int) int {
	return normalizeBitrateKbpsV3(fileBitrate)
}

// SourceBelowDirectPlayFloor reports whether a source with this video codec,
// normalized bit depth (models.NormalizeVideoBitDepth) and FloorBitrateKbps is
// at or below the floor in one of the codecs it covers. H.264 qualifies only
// at 8 bits: High 10 decodes in software on most devices and their GPUs, so a
// 10-bit H.264 source keeps its bitrate transcode. An unknown bitrate or H.264
// bit depth is "cannot tell", not "small".
func SourceBelowDirectPlayFloor(videoCodec string, bitDepth, bitrateKbps int) bool {
	return sourceUnderFloorV3(videoCodec, bitDepth, bitrateKbps, directPlayFloorKbpsV3)
}

// sourceUnderFloorV3 is SourceBelowDirectPlayFloor for a floor of floorKbps.
func sourceUnderFloorV3(videoCodec string, bitDepth, bitrateKbps, floorKbps int) bool {
	if bitrateKbps <= 0 || bitrateKbps > floorKbps {
		return false
	}
	switch normalizeCodecV3(videoCodec) {
	case transcodeCodecH264:
		return bitDepth == 8
	case transcodeCodecHEVC:
		return true
	}
	return false
}

// belowDirectPlayFloorV3 reports whether bitrate is no reason to re-encode
// file for this request. Under the hard floor that holds against every
// reduction: a bandwidth estimate, a request or server cap, a rung the viewer
// picked. Under the soft floor it holds while softFloorAppliesV3 does. A
// device's maximum resolution is a capability, not a quality choice, so a
// source taller than it still encodes.
func belowDirectPlayFloorV3(file *models.MediaFile, source SourceDescriptorV3, request StartRequestV3, serverCapKbps int) bool {
	if file == nil {
		return false
	}
	if ceiling := resolutionHeightV3(request.Capabilities.MaxResolution); ceiling > 0 && source.Height > ceiling {
		return false
	}
	rate := FloorBitrateKbps(file.Bitrate)
	return SourceBelowDirectPlayFloor(source.VideoCodec, source.BitDepth, rate) ||
		softFloorAppliesV3(request, serverCapKbps, rate) && sourceUnderFloorV3(source.VideoCodec, source.BitDepth, rate, softDirectPlayFloorKbpsV3)
}

// softFloorAppliesV3 reports whether the soft floor holds for a source of
// rateKbps. A stall yields it: observed_rebuffer marks both the replan that
// reports one and a start or replan the connection's learned limit lowered
// (applyLearnedLimit), so a link that cannot carry the source gets its
// transcode for the limit's 24 hours. A client cap under
// softFloorMinClientCapKbpsV3, a quality the viewer picked from the menu (a
// compound rung; a plain resolution is usually a stored default) and a binding
// administrator cap yield it too.
func softFloorAppliesV3(request StartRequestV3, serverCapKbps, rateKbps int) bool {
	if request.BandwidthEstimateSource == BandwidthEstimateObservedRebufferV3 {
		return false
	}
	if clientCap := optionalValueV3(request.BandwidthCapKbps); clientCap > 0 && clientCap < softFloorMinClientCapKbpsV3 {
		return false
	}
	if _, picked := ladderRungForLabelV3(request.QualityPreference); picked {
		return false
	}
	return serverCapKbps <= 0 || rateKbps <= serverCapKbps
}

// floorQualityV3 is quality with its bitrate reduction skipped, for the copy
// routes. An encode still needed for another reason (a codec the client lacks,
// a burned-in subtitle) targets the reduced quality instead
// (videoFactsV3.encodeQualityV3): it re-encodes anyway, and a weak link must not
// be sent the source's bitrate re-encoded.
func floorQualityV3(source SourceDescriptorV3, quality QualityResultV3) QualityResultV3 {
	if !quality.RequiresTranscode {
		return quality
	}
	floor := originalQualityResultV3(source)
	floor.Warnings = quality.Warnings
	return floor
}

// audioRemuxFitsCapV3 reports whether an audio-converting copy remux may run
// under the server's bitrate cap. The floor outranks the cap here too: the
// video stays the source, and only an audio track the client cannot take is
// replaced.
func (p *candidatePlannerV3) audioRemuxFitsCapV3(aacChannels int) bool {
	return p.belowFloor || audioRemuxFitsServerCapV3(p.input, p.file, aacChannels)
}

// encodeQualityV3 is the quality an encode of this file targets: the reduction
// the floor skipped for the copy routes, or the plan's quality otherwise.
func (f *videoFactsV3) encodeQualityV3() QualityResultV3 {
	if f.floorSkipped != nil {
		return *f.floorSkipped
	}
	return f.quality
}
