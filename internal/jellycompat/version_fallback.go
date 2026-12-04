package jellycompat

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"slices"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/lang"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

// compatNegotiatedSource is one version as PlaybackInfo offers it, held until
// the versions are ordered.
type compatNegotiatedSource struct {
	source       PlaybackMediaSource
	dto          mediaSourceDTO
	warmSubtitle bool
	version      catalog.FileVersion
	downloaded   []subtitles.DownloadedSubtitle
}

// compatNegotiationError is a refusal negotiate leaves to its caller: fatal for
// the version the client asked for, ignorable for a sibling.
type compatNegotiationError struct {
	status  int
	message string
}

// compatSubtitleBaseVersion returns the version a client's subtitle index
// refers to: the one it pinned, else the first listed. Clients read track
// indexes from a single source, and each version numbers its tracks differently.
func compatSubtitleBaseVersion(codec *ResourceIDCodec, versions []catalog.FileVersion, mediaSourceID string) catalog.FileVersion {
	for _, version := range versions {
		if mediaSourceID != "" && mediaSourceIDsEqual(codec.EncodeIntID(EncodedIDMediaSource, int64(version.FileID)), mediaSourceID) {
			return version
		}
	}
	return versions[0]
}

// compatSubtitleIndexForVersion moves a requested subtitle index from base onto
// version by language and forced state. Nil leaves version on its default,
// including for a downloaded track, which base cannot describe to another file.
func compatSubtitleIndexForVersion(base, version catalog.FileVersion, requested int) *int {
	if requested < 0 || base.FileID == version.FileID {
		return intPtr(requested)
	}
	choices := compatSubtitleChoices(compatSubtitleCandidates(base, nil))
	position := slices.IndexFunc(choices, func(choice playback.SubtitleChoice) bool { return choice.Index == requested })
	if position < 0 {
		return nil
	}
	want := choices[position]
	targets := compatSubtitleChoices(compatSubtitleCandidates(version, nil))
	if index := playback.MatchTextSubtitle(want, targets); index >= 0 {
		return intPtr(index)
	}
	for _, target := range targets {
		if compatSameSubtitle(want, target) {
			return intPtr(target.Index)
		}
	}
	return nil
}

// compatAudioIndexForVersion moves a requested audio stream index from base onto
// version with the native rule (playback.MatchAudioTrackAcrossVersions): each
// version numbers its streams differently, and the same position can hold a
// commentary or another layout.
func compatAudioIndexForVersion(base, version catalog.FileVersion, requested int) int {
	ordinal := requested - len(base.VideoTracks)
	if base.FileID == version.FileID || ordinal < 0 || ordinal >= len(base.AudioTracks) || len(version.AudioTracks) == 0 {
		return requested
	}
	return len(version.VideoTracks) + playback.MatchAudioTrackAcrossVersions(base.AudioTracks, version.AudioTracks, ordinal)
}

func compatSubtitleChoices(candidates []compatSubtitleCandidate) []playback.SubtitleChoice {
	choices := make([]playback.SubtitleChoice, 0, len(candidates))
	for _, candidate := range candidates {
		choices = append(choices, playback.SubtitleChoice{
			Index: candidate.Index, Language: candidate.Language, Title: candidate.Label, Codec: candidate.Codec,
			Forced: candidate.Forced, HearingImpaired: candidate.HearingImpaired,
		})
	}
	return choices
}

func compatSameSubtitle(a, b playback.SubtitleChoice) bool {
	language := lang.PrimaryLanguage(a.Language)
	return language != "" && a.Forced == b.Forced && language == lang.PrimaryLanguage(b.Language)
}

// compatSelectedSubtitle returns the track source has selected, if any.
func compatSelectedSubtitle(source PlaybackMediaSource, downloaded []subtitles.DownloadedSubtitle) (playback.SubtitleChoice, bool) {
	selected := effectiveCompatSubtitleStreamIndex(source)
	if selected == nil {
		return playback.SubtitleChoice{}, false
	}
	choices := compatSubtitleChoices(compatSubtitleCandidates(source.Version, downloaded))
	position := slices.IndexFunc(choices, func(choice playback.SubtitleChoice) bool { return choice.Index == *selected })
	if position < 0 {
		return playback.SubtitleChoice{}, false
	}
	return choices[position], true
}

// compatBitmapBurnIn reports a source whose selected bitmap subtitle can only be
// shown by burning it in. A client that embeds it while direct playing renders
// it itself.
func compatBitmapBurnIn(source PlaybackMediaSource, downloaded []subtitles.DownloadedSubtitle) bool {
	selected, ok := compatSelectedSubtitle(source, downloaded)
	return ok && playback.NeedsBurnIn(selected.Codec) && !source.SupportsDirectPlay
}

// compatReplaceBitmapSubtitle selects a text track in the same language when the
// selected bitmap subtitle would need burn-in, and the text track has a route.
// Jellyfin clients keep the track list they were given, so a request for the
// bitmap track simply plays the text track.
func compatReplaceBitmapSubtitle(source *PlaybackMediaSource, profile DeviceProfile, downloaded []subtitles.DownloadedSubtitle, alwaysBurn bool) {
	deliver := func(candidate PlaybackMediaSource) PlaybackMediaSource {
		applyCompatSubtitleDelivery(&candidate, profile, alwaysBurn)
		applyCompatDownloadedSubtitleDelivery(&candidate, profile, downloaded)
		return candidate
	}
	if !compatBitmapBurnIn(deliver(*source), downloaded) {
		return
	}
	want, _ := compatSelectedSubtitle(*source, downloaded)
	index := playback.MatchTextSubtitle(want, compatSubtitleChoices(compatSubtitleCandidates(source.Version, downloaded)))
	if index < 0 {
		return
	}
	replaced := *source
	replaced.SelectedSubtitleStreamIndex = intPtr(index)
	// Only when that removes the video encode: a video re-encoded anyway keeps
	// the subtitle the viewer picked.
	if delivered := deliver(replaced); !compatSourceEncodes(delivered) {
		source.SelectedSubtitleStreamIndex = intPtr(index)
	}
}

// compatSourceEncodes reports a source that plays only by re-encoding video.
func compatSourceEncodes(source PlaybackMediaSource) bool {
	if source.SupportsDirectPlay || source.SupportsDirectStream {
		return false
	}
	return !compatHLSCopiesVideo(source) || !source.SupportsTranscoding
}

// compatKeepsTracks reports whether moving from current to candidate keeps what
// the viewer selected: the audio language, and the subtitle's language and
// forced state in any format.
func compatKeepsTracks(current, candidate compatNegotiatedSource) bool {
	if !playback.SameAudioLanguage(
		compatAudioTrack(current.source.Version, effectiveCompatAudioStreamIndex(current.source)).Language,
		compatAudioTrack(candidate.source.Version, effectiveCompatAudioStreamIndex(candidate.source)).Language,
	) {
		return false
	}
	want, ok := compatSelectedSubtitle(current.source, current.downloaded)
	if !ok {
		return true
	}
	got, ok := compatSelectedSubtitle(candidate.source, candidate.downloaded)
	return ok && compatSameSubtitle(want, got)
}

func compatVersionSlot(version catalog.FileVersion) playback.VersionSlot {
	return playback.VersionSlot{EditionKey: version.EditionKey, PresentationKind: version.PresentationKind, PresentationGroupKey: version.PresentationGroupKey}
}

// compatVersionWithoutEncode returns the cheapest of versions that plays
// without a video encode in place of negotiated's first version, which
// re-encodes, or nil. It is the native planVersionWithoutEncodeV3 rule: known
// bitrates lowest first, then unknown ones. A version already in negotiated
// costs nothing to check; the others are negotiated up to
// playback.MaxVersionTriesWithoutEncode, and one that fails is skipped because
// it was only ever an alternative.
func compatVersionWithoutEncode(
	ctx context.Context,
	negotiated []compatNegotiatedSource,
	versions []catalog.FileVersion,
	negotiate func(catalog.FileVersion) (*compatNegotiatedSource, *compatNegotiationError),
) *compatNegotiatedSource {
	current := negotiated[0]
	ordered := slices.DeleteFunc(slices.Clone(versions), func(version catalog.FileVersion) bool {
		return version.FileID == current.version.FileID || version.Unreadable ||
			version.PresentationPartIndex != current.version.PresentationPartIndex ||
			!playback.SameVersionSlot(compatVersionSlot(current.version), compatVersionSlot(version))
	})
	cost := func(version catalog.FileVersion) int {
		if version.Bitrate <= 0 {
			return math.MaxInt
		}
		return playback.NormalizeBitrateKbps(version.Bitrate)
	}
	slices.SortStableFunc(ordered, func(a, b catalog.FileVersion) int { return cmp.Compare(cost(a), cost(b)) })
	tries := 0
	for _, version := range ordered {
		var candidate *compatNegotiatedSource
		if i := slices.IndexFunc(negotiated, func(entry compatNegotiatedSource) bool { return entry.version.FileID == version.FileID }); i >= 0 {
			candidate = &negotiated[i]
		} else if tries < playback.MaxVersionTriesWithoutEncode {
			tries++
			candidate, _ = negotiate(version)
		}
		if candidate == nil || compatSourceEncodes(candidate.source) || !compatKeepsTracks(current, *candidate) {
			continue
		}
		slog.InfoContext(ctx, "jellycompat offered a version that plays without an encode first", "component", "jellycompat",
			"requested_file_id", current.version.FileID,
			"effective_file_id", version.FileID,
		)
		return candidate
	}
	return nil
}

// compatPreferVersionWithoutEncode puts the version compatVersionWithoutEncode
// picks first when negotiated's first version re-encodes: clients take the
// first playable source, and some see only the first. Many clients pin by
// default, so a pin is no reason to re-encode either. A pinned version stays
// behind the winner for a client that finds its source by id.
func compatPreferVersionWithoutEncode(
	ctx context.Context,
	negotiated []compatNegotiatedSource,
	versions []catalog.FileVersion,
	negotiate func(catalog.FileVersion) (*compatNegotiatedSource, *compatNegotiationError),
) []compatNegotiatedSource {
	winner := compatVersionWithoutEncode(ctx, negotiated, versions, negotiate)
	if winner == nil {
		return negotiated
	}
	ordered := []compatNegotiatedSource{*winner}
	for _, entry := range negotiated {
		if entry.version.FileID != winner.version.FileID {
			ordered = append(ordered, entry)
		}
	}
	return ordered
}
