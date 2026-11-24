package playback

import (
	"slices"

	"github.com/Silo-Server/silo-server/internal/models"
)

// directPlayFloorKbpsV3 is the file bitrate at or below which an 8-bit H.264
// or an HEVC source is never re-encoded to lower its bitrate. 12 Mbps covers typical
// 1080p web releases, whose re-encode to a ladder rung spends a GPU slot to
// send a worse picture. It is deliberately a constant: a setting would make
// "small sources are never re-encoded for bitrate" a property of stored state.
// Both the native planner and jellycompat compare it with FloorBitrateKbps.
const directPlayFloorKbpsV3 = 12_000

// warningQualityReductionBelowFloorV3 names a plan that skipped a quality
// reduction because the source is under directPlayFloorKbpsV3.
const warningQualityReductionBelowFloorV3 = "quality_reduction_below_floor"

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
	if bitrateKbps <= 0 || bitrateKbps > directPlayFloorKbpsV3 {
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
// file for this request: not a bandwidth estimate, a request or server cap,
// nor a rung the viewer picked. A device's maximum resolution is a
// capability, not a quality choice, so a source taller than it still encodes.
func belowDirectPlayFloorV3(file *models.MediaFile, source SourceDescriptorV3, request StartRequestV3) bool {
	if file == nil || !SourceBelowDirectPlayFloor(source.VideoCodec, source.BitDepth, FloorBitrateKbps(file.Bitrate)) {
		return false
	}
	ceiling := resolutionHeightV3(request.Capabilities.MaxResolution)
	return ceiling <= 0 || source.Height <= 0 || source.Height <= ceiling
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
	floor.Warnings = append(append([]DegradationWarningV3(nil), quality.Warnings...), DegradationWarningV3{
		Code:    warningQualityReductionBelowFloorV3,
		Message: "The source is small enough to deliver as it is; the quality reduction was skipped.",
	})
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

// withoutFloorWarningV3 drops the floor's warning from an encode's plan: the
// encode delivers the reduction the floor skipped for the copy routes.
func withoutFloorWarningV3(warnings []DegradationWarningV3) []DegradationWarningV3 {
	return slices.DeleteFunc(slices.Clone(warnings), func(w DegradationWarningV3) bool {
		return w.Code == warningQualityReductionBelowFloorV3
	})
}
