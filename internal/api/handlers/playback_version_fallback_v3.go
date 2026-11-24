package handlers

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// planVersionWithoutEncodeV3 replaces planned, which re-encodes video, with
// another version of the title that plays without an encode. A library that
// holds a Blu-ray remux usually also holds a release that direct plays, and a
// video re-encode is the most expensive thing this server does. The versions
// are tried tallest first, then by bitrate (versionsBestFirstV3), so the first
// that plays is also the best one that does: a 4K HDR10 release beats a 1080p
// SDR one on a device that plays both. Only versions of the same part qualify.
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
	for _, alternate := range versionsBestFirstV3(f.alternates) {
		if alternate == nil || alternate.ID == planned.file.ID || alternate.PresentationPartIndex != planned.file.PresentationPartIndex {
			continue
		}
		if tries == playback.MaxVersionTriesWithoutEncode {
			break
		}
		tries++
		candidate, subtitleDropped, ok := h.planAlternateCandidateV3(ctx, f, planned.request, alternate)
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

// audioTrackLanguageV3 is the language of file's audio track at index, empty
// when it has no such track.
func audioTrackLanguageV3(file *models.MediaFile, index int) string {
	if file == nil || index < 0 || index >= len(file.AudioTracks) {
		return ""
	}
	return file.AudioTracks[index].Language
}

// versionsBestFirstV3 orders alternates tallest first, then by bitrate. The
// rescue order of findAlternateFiles puts non-4K and SDR first, which is right
// for a version that cannot play at all but would pick the weakest copy here.
func versionsBestFirstV3(alternates []*models.MediaFile) []*models.MediaFile {
	height := func(file *models.MediaFile) int {
		if file == nil || len(file.VideoTracks) == 0 {
			return 0
		}
		return file.VideoTracks[0].Height
	}
	ordered := slices.Clone(alternates)
	slices.SortStableFunc(ordered, func(a, b *models.MediaFile) int {
		if c := cmp.Compare(height(b), height(a)); c != 0 {
			return c
		}
		if a == nil || b == nil {
			return 0
		}
		return cmp.Compare(b.Bitrate, a.Bitrate)
	})
	return ordered
}
