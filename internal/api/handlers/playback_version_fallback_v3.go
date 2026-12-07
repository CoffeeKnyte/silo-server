package handlers

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"slices"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// planVersionWithoutEncodeV3 replaces planned, which re-encodes video, with
// another version of the title that plays without an encode. A library that
// holds a Blu-ray remux usually also holds a release that direct plays, and a
// video re-encode is the most expensive thing this server does. The versions
// are tried cheapest first (versionsCheapestFirstV3): a small copy is the one
// most likely to play as it is, so the limited tries reach it, and it costs
// the least bandwidth. Only versions of the same part qualify.
// Which file a transcode should use instead is left to
// prefer_lower_version_transcode.
//
// Substitution is an optimization, never a rescue: a version that would cost
// the viewer their subtitle or audio language, still encodes, fails preflight,
// or is refused leaves planned as it is. fallback is called only when planned
// encodes, so a start that copies never lists the item's versions for it.
func (h *PlaybackHandler) planVersionWithoutEncodeV3(ctx context.Context, fallback func() alternateFallbackV3, planned alternateCandidateV3) alternateCandidateV3 {
	if planned.result.Terminal != nil || planned.result.PlayMethod != playback.PlayTranscode {
		return planned
	}
	f := fallback()
	tries := 0
	for _, alternate := range versionsCheapestFirstV3(f.alternates) {
		if alternate == nil || alternate.ID == planned.file.ID || alternate.PresentationPartIndex != planned.file.PresentationPartIndex {
			continue
		}
		if tries == playback.MaxVersionTriesWithoutEncode {
			break
		}
		tries++
		candidate, subtitleDropped, ok := h.planAlternateCandidateV3(ctx, f, planned.request, alternate)
		if ok && subtitleDropped {
			candidate, subtitleDropped = h.planTextSubtitleStandInV3(ctx, f, planned, candidate)
		}
		if !ok || subtitleDropped || candidate.result.Terminal != nil || candidate.result.PlayMethod == playback.PlayTranscode ||
			!playback.SameAudioLanguage(audioTrackLanguageV3(planned.file, planned.audioIndex), audioTrackLanguageV3(candidate.file, candidate.audioIndex)) {
			continue
		}
		slog.InfoContext(ctx, "playback substituted a version that plays without an encode", logComponentKey, playbackLogValueV3,
			"requested_file_id", planned.file.ID, "effective_file_id", candidate.file.ID, "play_method", string(candidate.result.PlayMethod))
		return candidate
	}
	return planned
}

// planTextSubtitleStandInV3 plans candidate again with a text track that stands
// in for the viewer's subtitle, when the exact remap found none on its version.
// Release copies label the same track differently ("en-US" for "en", an SDH
// track without the flag), and the stand-in is the rule jellycompat's version
// fallback applies (playback.MatchTextSubtitle): same language and forced
// state. dropped stays true when candidate's version has no such track.
func (h *PlaybackHandler) planTextSubtitleStandInV3(ctx context.Context, f alternateFallbackV3, planned, candidate alternateCandidateV3) (_ alternateCandidateV3, dropped bool) {
	index, ok := playback.TextSubtitleStandInV3(planned.file, candidate.file, planned.request)
	if !ok {
		return candidate, true
	}
	candidate.request.SubtitleTrackIndex = &index
	candidate.request.SubtitleTrackID = playback.TrackIDV3(candidate.file.ID, "subtitle", index)
	candidate.result, candidate.toneMapErr = h.planPlaybackWithCapabilitiesV3(ctx, h.plannerInputV3(ctx, f.planning, candidate.request, candidate.file, candidate.audioIndex))
	if candidate.result.Plan != nil {
		candidate.result.Plan.DegradationWarnings = append(candidate.result.Plan.DegradationWarnings, playback.SubtitleReplacedWarningV3())
	}
	return candidate, false
}

// audioTrackLanguageV3 is the language of file's audio track at index, empty
// when it has no such track.
func audioTrackLanguageV3(file *models.MediaFile, index int) string {
	if file == nil || index < 0 || index >= len(file.AudioTracks) {
		return ""
	}
	return file.AudioTracks[index].Language
}

// versionsCheapestFirstV3 orders alternates by bitrate, lowest first, with
// unknown bitrates last. The rescue order of findAlternateFiles instead puts
// the best version that can get around a refusal first.
func versionsCheapestFirstV3(alternates []*models.MediaFile) []*models.MediaFile {
	cost := func(file *models.MediaFile) int {
		if file == nil || file.Bitrate <= 0 {
			return math.MaxInt
		}
		return playback.NormalizeBitrateKbps(file.Bitrate)
	}
	ordered := slices.Clone(alternates)
	slices.SortStableFunc(ordered, func(a, b *models.MediaFile) int { return cmp.Compare(cost(a), cost(b)) })
	return ordered
}
