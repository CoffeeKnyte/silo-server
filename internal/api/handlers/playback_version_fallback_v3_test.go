package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// versionFallbackHandler wires a handler whose requested file transcodes and
// whose library holds the supplied sibling versions.
func versionFallbackHandler(t *testing.T, source *models.MediaFile, siblings ...*models.MediaFile) *PlaybackHandler {
	t.Helper()
	files := map[int]*models.MediaFile{source.ID: source}
	versions := []*models.MediaFile{source}
	for _, sibling := range siblings {
		files[sibling.ID] = sibling
		versions = append(versions, sibling)
	}
	handler := newKeyedPlaybackHandler(playback.NewSessionManager(0, 0), mapPlaybackFileResolver{files: files})
	handler.FileVersionFetcher = testPlaybackFileVersionFetcher{byContent: map[string][]*models.MediaFile{source.ContentID: versions}}
	handler.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{"allow_4k_transcode": "false"}}
	handler.ItemAccess = allowAllPlaybackItemAccess{}
	handler.PlaybackConfig = playbackTestConfig(writePlaybackTestFFmpeg(t), t.TempDir())
	// Real recipe versions: the transport validates a plan's advertised
	// transformations against this registry, so a placeholder version
	// terminates the start before the substitution under test is reached.
	presetLocalRegistryV3(handler, playback.NewTransformationRegistryV3([]playback.TransformationSpecV3{
		{Name: playback.TransformationAudioToAACV3, RecipeVersion: playback.TransformationAudioToAACRecipeVersionV3, Available: true},
		{Name: playback.TransformationVideoToH264V3, RecipeVersion: playback.TransformationVideoToH264RecipeVersionV3, Available: true},
	}))
	return handler
}

// versionFallbackRequest asks for a route the client can adapt, so a source the
// client cannot direct play produces a transcode rather than a terminal.
func versionFallbackRequest() playback.StartRequestV3 {
	request := v3HandlerStartRequest()
	request.QualityPreference = "auto"
	request.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3] = playback.DeliveryCapabilityV3{Enabled: true, SupportedOnDevice: true}
	return request
}

// versionFallbackSibling clones the fixture into another version of the same
// title at the given codec and bitrate.
func versionFallbackSibling(t *testing.T, source *models.MediaFile, id int, codec string, bitrate int) *models.MediaFile {
	t.Helper()
	value := *source
	sibling := &value
	sibling.ID = id
	sibling.FilePath = writePlaybackTestMediaFile(t, "sibling.mp4")
	sibling.CodecVideo = codec
	sibling.Bitrate = bitrate
	sibling.ExternalSubtitles = nil
	sibling.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	sibling.VideoTracks[0].Codec = codec
	sibling.VideoTracks[0].Bitrate = bitrate
	return sibling
}

func startVersionFallbackPlayback(t *testing.T, handler *PlaybackHandler, request playback.StartRequestV3) playback.DecisionResponseV3 {
	t.Helper()
	response := startPlayableDecisionV2(t, handler, marshalV3StartRequest(t, request))
	t.Cleanup(func() { handler.tm.CloseTranscodeSession(response.SessionID, "") })
	return response
}

// An unsupported codec is the clearest case: the client cannot decode VC-1 at
// all, so the requested file can only be re-encoded, while the H.264 sibling
// direct plays.
func TestHandleStartPlaybackV3SubstitutesH264VersionForUnsupportedCodec(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	sibling := versionFallbackSibling(t, source, 84, "h264", 4_000)

	handler := versionFallbackHandler(t, source, sibling)
	response := startVersionFallbackPlayback(t, handler, versionFallbackRequest())

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want a plan on the H.264 sibling", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != sibling.ID {
		t.Fatalf("effective file = %d, want the H.264 sibling %d", response.PlaybackPlan.EffectiveMediaFileID, sibling.ID)
	}
	if response.PlaybackPlan.Delivery == playback.DeliveryTranscodeHLSV3 {
		t.Fatalf("delivery = %q, want a source-preserving route after substitution", response.PlaybackPlan.Delivery)
	}
	if response.PlaybackPlan.RequestedMediaFileID != source.ID {
		t.Fatalf("requested file = %d, want the originally requested %d", response.PlaybackPlan.RequestedMediaFileID, source.ID)
	}
}

// Parts of a multi-part movie share its edition, so they are listed as its
// versions. Another part is different content: it must never stand in for the
// part requested, however cheaply it plays.
func TestHandleStartPlaybackV3NeverSubstitutesAnotherPart(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	source.PresentationPartIndex, source.PresentationPartTotal = 1, 2
	otherPart := versionFallbackSibling(t, source, 84, "h264", 4_000)
	otherPart.PresentationPartIndex = 2

	response := startVersionFallbackPlayback(t, versionFallbackHandler(t, source, otherPart), versionFallbackRequest())
	if response.PlaybackPlan == nil || response.PlaybackPlan.EffectiveMediaFileID != source.ID {
		t.Fatalf("response = %#v, want part 1 itself", response.PlaybackPlan)
	}
}

// The remux case: same codec, but a bitrate above what the client declared it
// can decode. This is the 1080p Blu-ray remux next to WEB-DLs. Every other
// version direct plays, so the cheapest known one wins.
func TestHandleStartPlaybackV3SubstitutesCheapestVersionThatPlaysWithoutAnEncode(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.Bitrate = 40_000
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Bitrate = 40_000
	unknown := versionFallbackSibling(t, source, 83, "h264", 0)
	unknown.VideoTracks[0].Bitrate = 1_000
	larger := versionFallbackSibling(t, source, 84, "h264", 12_000)
	cheapest := versionFallbackSibling(t, source, 85, "h264", 4_000)

	handler := versionFallbackHandler(t, source, unknown, larger, cheapest)
	response := startVersionFallbackPlayback(t, handler, versionFallbackRequest())

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want a plan on another version", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != cheapest.ID || response.PlaybackPlan.Delivery == playback.DeliveryTranscodeHLSV3 {
		t.Fatalf("effective file = %d delivery = %q, want the cheapest version %d without an encode",
			response.PlaybackPlan.EffectiveMediaFileID, response.PlaybackPlan.Delivery, cheapest.ID)
	}
}

// An HEVC sibling is only worth switching to when it removes the re-encode.
// This client decodes H.264 only, so the HEVC version would transcode exactly
// like the requested one -- with a more expensive decode -- and the original
// transcode must stand rather than turning into a terminal.
func TestHandleStartPlaybackV3KeepsTranscodeWhenHEVCVersionStillTranscodes(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	sibling := versionFallbackSibling(t, source, 84, "hevc", 4_000)

	handler := versionFallbackHandler(t, source, sibling)
	response := startVersionFallbackPlayback(t, handler, versionFallbackRequest())

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want the original transcode plan", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != source.ID || response.PlaybackPlan.Delivery != playback.DeliveryTranscodeHLSV3 {
		t.Fatalf("effective file = %d delivery = %q, want the requested file transcoding", response.PlaybackPlan.EffectiveMediaFileID, response.PlaybackPlan.Delivery)
	}
}

// Substitution is an optimization, so it must never be paid for with the
// viewer's subtitle track: a sibling that cannot carry the selected subtitle is
// declined and the transcode stands.
func TestHandleStartPlaybackV3KeepsTranscodeWhenSubtitleIsMissingFromCheaperVersion(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	source.ExternalSubtitles = []models.ExternalSubtitle{{Path: writePlaybackTestMediaFile(t, "movie.eng.srt"), Language: "eng", Format: "srt"}}
	sibling := versionFallbackSibling(t, source, 84, "h264", 4_000)

	handler := versionFallbackHandler(t, source, sibling)
	request := versionFallbackRequest()
	// The client must be able to receive the sidecar on the requested file for
	// "the subtitle survives" to mean anything: a delivery that declares no
	// subtitle capability terminals on the source before substitution is even
	// considered, which would pass this test for the wrong reason.
	hls := request.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3]
	hls.Subtitles.SidecarText = true
	request.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3] = hls
	subtitleIndex := 0
	request.SubtitleTrackID = playback.TrackIDV3(source.ID, "subtitle", subtitleIndex)
	request.SubtitleTrackIndex = &subtitleIndex
	response := startVersionFallbackPlayback(t, handler, request)

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want the original transcode plan kept", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != source.ID {
		t.Fatalf("effective file = %d, want the requested file %d so the subtitle survives", response.PlaybackPlan.EffectiveMediaFileID, source.ID)
	}
}

// Release copies label the same subtitle differently: a web release tags its
// English track "en-US" where the remux says "en". The exact remap drops that
// track, and the remux used to re-encode for nothing; the same-language text
// track now stands in, and the plan says so.
func TestHandleStartPlaybackV3SubstitutesVersionWithSameLanguageSubtitleUnderAnotherTag(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	source.ExternalSubtitles = []models.ExternalSubtitle{{Path: writePlaybackTestMediaFile(t, "movie.en.srt"), Language: "en", Format: "srt"}}
	sibling := versionFallbackSibling(t, source, 84, "h264", 4_000)
	sibling.ExternalSubtitles = []models.ExternalSubtitle{{Path: writePlaybackTestMediaFile(t, "sibling.en-US.srt"), Language: "en-US", Format: "srt"}}

	request := versionFallbackRequest()
	hls := request.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3]
	hls.Subtitles.SidecarText = true
	request.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3] = hls
	subtitleIndex := 0
	request.SubtitleTrackID = playback.TrackIDV3(source.ID, "subtitle", subtitleIndex)
	request.SubtitleTrackIndex = &subtitleIndex
	plan := startVersionFallbackPlayback(t, versionFallbackHandler(t, source, sibling), request).PlaybackPlan

	if plan.EffectiveMediaFileID != sibling.ID || plan.Delivery == playback.DeliveryTranscodeHLSV3 {
		t.Fatalf("effective file = %d delivery = %q, want the sibling %d without an encode", plan.EffectiveMediaFileID, plan.Delivery, sibling.ID)
	}
	if want := playback.TrackIDV3(sibling.ID, "subtitle", 0); plan.Subtitle.TrackID != want {
		t.Fatalf("subtitle = %q, want the sibling's en-US track %q", plan.Subtitle.TrackID, want)
	}
	if !slices.Contains(plan.DegradationWarnings, playback.SubtitleReplacedWarningV3()) {
		t.Fatalf("warnings = %#v, want the subtitle-replaced warning", plan.DegradationWarnings)
	}
}

// The reason this commit exists: an HEVC-only title (anime is the common case)
// has no H.264 version to fall back to, so before this the requested file just
// transcoded. A client that decodes HEVC direct plays the cheaper sibling.
func TestHandleStartPlaybackV3SubstitutesHEVCVersionForHEVCCapableClient(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	sibling := versionFallbackSibling(t, source, 84, "hevc", 4_000)
	sibling.VideoTracks[0].Profile = "main"

	handler := versionFallbackHandler(t, source, sibling)
	request := versionFallbackRequest()
	request.Capabilities.CodecsVideo = append(request.Capabilities.CodecsVideo, "hevc")
	request.Capabilities.CodecsVideoHardware = append(request.Capabilities.CodecsVideoHardware, "hevc")
	request.Capabilities.VideoDecode = append(request.Capabilities.VideoDecode, playback.VideoDecodeCapabilityV3{
		Codec: "hevc", Profiles: []string{"main"}, Levels: []int{41}, BitDepths: []int{8},
		MaxWidth: 1920, MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 20_000, Hardware: true,
	})
	response := startVersionFallbackPlayback(t, handler, request)

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want a plan on the HEVC version", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != sibling.ID {
		t.Fatalf("effective file = %d, want the HEVC sibling %d", response.PlaybackPlan.EffectiveMediaFileID, sibling.ID)
	}
	if response.PlaybackPlan.Delivery == playback.DeliveryTranscodeHLSV3 {
		t.Fatalf("delivery = %q, want the re-encode removed", response.PlaybackPlan.Delivery)
	}
}

// The cheaper HEVC version is tried first, but this client cannot decode it, so
// selection falls through to the H.264 sibling rather than giving up.
func TestHandleStartPlaybackV3FallsThroughToH264WhenHEVCIsUndecodable(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	hevc := versionFallbackSibling(t, source, 84, "hevc", 3_000)
	h264 := versionFallbackSibling(t, source, 85, "h264", 6_000)

	handler := versionFallbackHandler(t, source, hevc, h264)
	response := startVersionFallbackPlayback(t, handler, versionFallbackRequest())

	if response.PlaybackPlan == nil {
		t.Fatalf("terminal = %#v, want a plan on the H.264 version", response.Terminal)
	}
	if response.PlaybackPlan.EffectiveMediaFileID != h264.ID {
		t.Fatalf("effective file = %d, want the H.264 sibling %d", response.PlaybackPlan.EffectiveMediaFileID, h264.ID)
	}
}

// A pinned version is the viewer's explicit pick (or a Watch Together
// timeline), so it holds even when a cheaper sibling would avoid the encode.
func TestHandleStartPlaybackV3VersionPinHoldsOverCheaperVersion(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.Bitrate = 20_000
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	sibling := versionFallbackSibling(t, source, 84, "h264", 4_000)
	handler := versionFallbackHandler(t, source, sibling)
	request := versionFallbackRequest()
	pinned := false
	request.AllowAlternateVersions = &pinned
	rr := httptest.NewRecorder()
	startPlaybackV2IntoRecorder(t, handler, rr, request)
	var response playback.DecisionResponseV3
	if rr.Code != http.StatusCreated || json.Unmarshal(rr.Body.Bytes(), &response) != nil || response.PlaybackPlan == nil {
		t.Fatalf("start status=%d body=%s", rr.Code, rr.Body.String())
	}
	t.Cleanup(func() { handler.tm.CloseTranscodeSession(response.SessionID, "") })
	if response.PlaybackPlan.EffectiveMediaFileID != source.ID {
		t.Fatalf("effective file = %d, want the pinned file %d", response.PlaybackPlan.EffectiveMediaFileID, source.ID)
	}
}

func TestHandleStartPlaybackV3DeclinesCheaperVersionInAnotherAudioLanguage(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "vc1"
	source.Bitrate = 20_000
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Codec = "vc1"
	source.AudioTracks = append([]models.AudioTrack(nil), source.AudioTracks...)
	source.AudioTracks[0].Language = "ja"
	sibling := versionFallbackSibling(t, source, 84, "h264", 4_000)
	sibling.AudioTracks = append([]models.AudioTrack(nil), source.AudioTracks...)
	sibling.AudioTracks[0].Language = "en"

	response := startVersionFallbackPlayback(t, versionFallbackHandler(t, source, sibling), versionFallbackRequest())
	if response.PlaybackPlan == nil || response.PlaybackPlan.EffectiveMediaFileID != source.ID {
		t.Fatalf("response = %#v, want the requested file so the audio language survives", response)
	}
}

// bitmapSubtitleSource is a file the client cannot show its embedded PGS track
// on without burn-in, requested with that track selected.
func bitmapSubtitleSource(t *testing.T, externals ...models.ExternalSubtitle) (*models.MediaFile, playback.StartRequestV3) {
	t.Helper()
	source := v3HandlerFixtureFile(t)
	source.Bitrate = 20_000
	source.VideoTracks = append([]models.VideoTrack(nil), source.VideoTracks...)
	source.VideoTracks[0].Bitrate = 20_000
	source.ExternalSubtitles = externals
	source.SubtitleTracks = []models.SubtitleTrack{{Index: 3, Codec: "hdmv_pgs_subtitle", Language: "en", Title: "SDH"}}
	request := versionFallbackRequest()
	for class, delivery := range request.ClientPlaybackContext.Deliveries {
		delivery.Subtitles.SidecarText = true
		request.ClientPlaybackContext.Deliveries[class] = delivery
	}
	index := len(externals)
	request.SubtitleTrackIndex = &index
	request.SubtitleTrackID = playback.TrackIDV3(source.ID, "subtitle", index)
	return source, request
}

// A same-language text track stands in for a PGS pick that would otherwise be
// burned in, so the video is not re-encoded. Without one the burn-in stays:
// the viewer keeps the subtitle they chose.
func TestHandleStartPlaybackV3BitmapSubtitleUsesSameLanguageText(t *testing.T) {
	for _, tc := range []struct {
		name         string
		sidecar      bool
		encodes      bool
		wantSubtitle playback.SubtitleModeV3
		wantEncode   bool
	}{
		{name: "same-language text on the file", sidecar: true, wantSubtitle: playback.SubtitleRenderV3},
		{name: "no text keeps the burn-in", wantSubtitle: playback.SubtitleBurnInV3, wantEncode: true},
		{name: "a video re-encoded anyway keeps the picked subtitle", sidecar: true, encodes: true, wantSubtitle: playback.SubtitleBurnInV3, wantEncode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var externals []models.ExternalSubtitle
			if tc.sidecar {
				externals = append(externals, models.ExternalSubtitle{Path: writePlaybackTestMediaFile(t, "movie.en.sdh.srt"), Language: "en", Format: "srt", HearingImpaired: true})
			}
			source, request := bitmapSubtitleSource(t, externals...)
			if tc.encodes {
				source.CodecVideo, source.VideoTracks[0].Codec = "vc1", "vc1"
			}
			response := startVersionFallbackPlayback(t, versionFallbackHandler(t, source), request)
			plan := response.PlaybackPlan
			if plan == nil {
				t.Fatalf("terminal = %#v, want a plan", response.Terminal)
			}
			if plan.Subtitle.Mode != tc.wantSubtitle || (plan.Delivery == playback.DeliveryTranscodeHLSV3) != tc.wantEncode {
				t.Fatalf("subtitle = %q delivery = %q", plan.Subtitle.Mode, plan.Delivery)
			}
		})
	}
}
