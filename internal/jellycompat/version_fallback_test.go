package jellycompat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	versionFallbackRemuxID = 788295
	versionFallbackCopyID  = 3095817
	// versionFallbackProfile matches Jellyfin Web on Firefox: no MKV direct play,
	// HLS copy, and WebVTT sidecars for text subtitles.
	versionFallbackProfile = `"DeviceProfile":{` +
		`"DirectPlayProfiles":[{"Container":"mp4","Type":"Video","VideoCodec":"h264","AudioCodec":"aac"}],` +
		`"TranscodingProfiles":[{"Type":"Video","Protocol":"hls","Context":"Streaming","Container":"mp4","VideoCodec":"h264","AudioCodec":"aac"},` +
		`{"Type":"Video","Protocol":"hls","Context":"Streaming","Container":"ts","VideoCodec":"h264","AudioCodec":"aac"}],` +
		`"SubtitleProfiles":[{"Format":"vtt","Method":"External"}]}`
)

// versionFallbackRemux is a Blu-ray remux whose only embedded subtitle is PGS
// titled SDH, with the given sidecars.
func versionFallbackRemux(sidecars ...catalog.VersionSubtitleTrack) catalog.FileVersion {
	tracks := []catalog.VersionSubtitleTrack{{Index: 3, Codec: "hdmv_pgs_subtitle", Language: "en", Title: "SDH"}}
	return catalog.FileVersion{
		FileID: versionFallbackRemuxID, Container: "mkv", CodecVideo: "h264", CodecAudio: "truehd", Resolution: "1080p", Bitrate: 27_170,
		VideoTracks:    []models.VideoTrack{{Codec: "h264", Width: 1920, Height: 1080, Bitrate: 23_400}},
		AudioTracks:    []models.AudioTrack{{Codec: "truehd", Channels: 6, Language: "en"}, {Codec: "ac3", Channels: 6, Language: "en"}},
		SubtitleTracks: append(tracks, sidecars...),
	}
}

func versionFallbackCopy(sidecars ...catalog.VersionSubtitleTrack) catalog.FileVersion {
	return catalog.FileVersion{
		FileID: versionFallbackCopyID, Container: "mkv", CodecVideo: "h264", CodecAudio: "eac3", Resolution: "1080p", Bitrate: 7_644,
		VideoTracks:    []models.VideoTrack{{Codec: "h264", Width: 1920, Height: 1080, Bitrate: 7_000}},
		AudioTracks:    []models.AudioTrack{{Codec: "eac3", Channels: 6, Language: "en"}},
		SubtitleTracks: sidecars,
	}
}

func versionFallbackHandler(t *testing.T, settings map[string]string, versions ...catalog.FileVersion) (*PlaybackHandler, string) {
	t.Helper()
	codec := NewResourceIDCodec()
	handler := &PlaybackHandler{
		content:        &stubContentService{detail: &upstreamItemDetail{ContentID: "episode-1", Versions: versions}},
		codec:          codec,
		deviceProfiles: NewDeviceProfileStore(time.Hour, nil),
		playbackStore:  NewPlaybackSessionStore(time.Hour, nil),
		SettingsRepo:   stubSettingsReader{values: settings},
	}
	return handler, codec.EncodeStringID(EncodedIDItem, "episode-1")
}

func postPlaybackInfoSources(t *testing.T, handler *PlaybackHandler, route, body string) playbackInfoResponseDTO {
	t.Helper()
	recorder := servePlaybackInfo(handler, route, body)
	var response playbackInfoResponseDTO
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &response) != nil || len(response.MediaSources) == 0 {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	return response
}

func TestPlaybackInfoAvoidsBitmapBurnIn(t *testing.T) {
	sdhSidecar := catalog.VersionSubtitleTrack{Index: 4, Codec: "srt", Language: "en", External: true, HearingImpaired: true}
	copySubtitle := catalog.VersionSubtitleTrack{Index: 2, Codec: "subrip", Language: "en", Title: "SDH"}
	const pgsIndex = 3
	for _, tc := range []struct {
		name         string
		versions     []catalog.FileVersion
		pin          bool
		wantFile     int
		wantSubtitle int
		wantBurnIn   bool
	}{
		{
			name:     "same-language sidecar replaces the requested PGS",
			versions: []catalog.FileVersion{versionFallbackRemux(sdhSidecar), versionFallbackCopy(copySubtitle)},
			wantFile: versionFallbackRemuxID, wantSubtitle: 4,
		},
		{
			name:     "cheaper version with text goes first",
			versions: []catalog.FileVersion{versionFallbackRemux(), versionFallbackCopy(copySubtitle)},
			wantFile: versionFallbackCopyID, wantSubtitle: 2,
		},
		{
			name:     "a pinned client is moved too",
			versions: []catalog.FileVersion{versionFallbackRemux(), versionFallbackCopy(copySubtitle)},
			pin:      true,
			wantFile: versionFallbackCopyID, wantSubtitle: 2,
		},
		{
			name:     "no text anywhere keeps the burn-in",
			versions: []catalog.FileVersion{versionFallbackRemux()},
			wantFile: versionFallbackRemuxID, wantSubtitle: pgsIndex, wantBurnIn: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, route := versionFallbackHandler(t, nil, tc.versions...)
			pin := ""
			if tc.pin {
				pin = `"MediaSourceId":"` + handler.codec.EncodeIntID(EncodedIDMediaSource, versionFallbackRemuxID) + `",`
			}
			response := postPlaybackInfoSources(t, handler, route, `{`+pin+`"SubtitleStreamIndex":3,"MaxStreamingBitrate":120000000,`+versionFallbackProfile+`}`)
			first := response.MediaSources[0]
			if want := handler.codec.EncodeIntID(EncodedIDMediaSource, int64(tc.wantFile)); !mediaSourceIDsEqual(first.ID, want) {
				t.Fatalf("first source = %s, want file %d", first.ID, tc.wantFile)
			}
			_, source, ok := handler.playbackStore.FindByRoute("token-1", first.ID)
			if !ok || source == nil {
				t.Fatalf("source %s was not stored", first.ID)
			}
			selected := -1
			if index := effectiveCompatSubtitleStreamIndex(*source); index != nil {
				selected = *index
			}
			if selected != tc.wantSubtitle || source.SubtitleBurnIn != tc.wantBurnIn {
				t.Fatalf("subtitle = %d burn-in = %v, want %d and %v", selected, source.SubtitleBurnIn, tc.wantSubtitle, tc.wantBurnIn)
			}
			if !tc.wantBurnIn && !compatHLSCopiesVideo(*source) {
				t.Fatalf("source re-encodes video: %+v", source)
			}
		})
	}
}

// versionFallbackCheap is a cheaper copy with a text subtitle at stream 2.
func versionFallbackCheap(fileID, bitrate int) catalog.FileVersion {
	version := versionFallbackCopy(catalog.VersionSubtitleTrack{Index: 2, Codec: "subrip", Language: "en"})
	version.FileID, version.Bitrate = fileID, bitrate
	return version
}

// playbackInfoFiles posts body and returns the files it lists, in order.
func playbackInfoFiles(t *testing.T, handler *PlaybackHandler, route, body string) []int {
	t.Helper()
	var files []int
	for _, source := range postPlaybackInfoSources(t, handler, route, body).MediaSources {
		id, err := handler.codec.DecodeIntID(EncodedIDMediaSource, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, int(id))
	}
	return files
}

// versionFallbackEncodes asks for the remux's PGS track, which it burns in.
const versionFallbackEncodes = `"SubtitleStreamIndex":3,"MaxStreamingBitrate":120000000,` + versionFallbackProfile

func TestPlaybackInfoOffersTheCheapestVersionWithoutAnEncode(t *testing.T) {
	const cheapID = 4100001
	cheap, dear := versionFallbackCheap(cheapID, 3_000), versionFallbackCheap(cheapID+1, 9_000)
	unplayable := func(fileID int) catalog.FileVersion {
		version := versionFallbackCheap(fileID, 1_000)
		version.CodecVideo, version.VideoTracks = "mpeg2video", []models.VideoTrack{{Codec: "mpeg2video", Width: 720, Height: 480}}
		return version
	}
	otherEdition := versionFallbackCheap(cheapID+2, 1_000)
	otherEdition.EditionKey = "directors-cut"
	for _, tc := range []struct {
		name     string
		versions []catalog.FileVersion
		// unpinned and pinned list the files of each response, in order.
		unpinned, pinned []int
	}{
		{"the cheapest one", []catalog.FileVersion{dear, cheap}, []int{cheapID, versionFallbackRemuxID, cheapID + 1}, []int{cheapID, versionFallbackRemuxID}},
		{"one that encodes", []catalog.FileVersion{unplayable(cheapID)}, []int{versionFallbackRemuxID, cheapID}, []int{versionFallbackRemuxID}},
		{"cheaper ones that encode come first", []catalog.FileVersion{cheap, unplayable(1), unplayable(2)}, []int{cheapID, versionFallbackRemuxID, 1, 2}, []int{cheapID, versionFallbackRemuxID}},
		{"the tries run out", []catalog.FileVersion{cheap, unplayable(1), unplayable(2), unplayable(3)}, []int{cheapID, versionFallbackRemuxID, 1, 2, 3}, []int{versionFallbackRemuxID}},
		{"another edition uses no try", []catalog.FileVersion{cheap, unplayable(1), unplayable(2), otherEdition}, []int{cheapID, versionFallbackRemuxID, 1, 2, cheapID + 2}, []int{cheapID, versionFallbackRemuxID}},
	} {
		for _, pin := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, pinned %t", tc.name, pin), func(t *testing.T) {
				handler, route := versionFallbackHandler(t, nil, append([]catalog.FileVersion{versionFallbackRemux()}, tc.versions...)...)
				body, want := versionFallbackEncodes, tc.unpinned
				if pin {
					body = `"MediaSourceId":"` + handler.codec.EncodeIntID(EncodedIDMediaSource, versionFallbackRemuxID) + `",` + body
					want = tc.pinned
				}
				if got := playbackInfoFiles(t, handler, route, `{`+body+`}`); !slices.Equal(got, want) {
					t.Fatalf("files = %v, want %v", got, want)
				}
			})
		}
	}
}

// A device that can already play the larger version keeps it: only a re-encode
// earns the cheaper version the front of the list.
func TestPlaybackInfoKeepsAVersionThatPlaysWithoutAnEncode(t *testing.T) {
	remux := versionFallbackRemux()
	remux.SubtitleTracks = nil
	handler, route := versionFallbackHandler(t, nil, remux, versionFallbackCopy())
	if got := playbackInfoFiles(t, handler, route, `{`+versionFallbackProfile+`}`); got[0] != versionFallbackRemuxID {
		t.Fatalf("files = %v, want the remux first", got)
	}
}

func TestCompatVersionWithoutEncode(t *testing.T) {
	encoding := func(version catalog.FileVersion) compatNegotiatedSource {
		return compatNegotiatedSource{version: version, source: PlaybackMediaSource{Version: version, SupportsTranscoding: true}}
	}
	playing := func(version catalog.FileVersion) compatNegotiatedSource {
		return compatNegotiatedSource{version: version, source: PlaybackMediaSource{Version: version, SupportsDirectPlay: true}}
	}
	remux := versionFallbackRemux()
	for _, tc := range []struct {
		name   string
		mutate func(*catalog.FileVersion)
		encode bool
		want   int
	}{
		{name: "a version that direct plays", want: versionFallbackCopyID},
		{name: "a version of unknown bitrate", mutate: func(v *catalog.FileVersion) { v.Bitrate = 0 }, want: versionFallbackCopyID},
		{name: "a version that still encodes", encode: true},
		{name: "another edition", mutate: func(v *catalog.FileVersion) { v.EditionKey = "directors-cut" }},
		{name: "another part", mutate: func(v *catalog.FileVersion) { v.PresentationPartIndex = 2 }},
		{name: "another audio language", mutate: func(v *catalog.FileVersion) { v.AudioTracks = []models.AudioTrack{{Language: "ja"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := versionFallbackCopy()
			if tc.mutate != nil {
				tc.mutate(&candidate)
			}
			offered := playing(candidate)
			if tc.encode {
				offered = encoding(candidate)
			}
			negotiate := func(catalog.FileVersion) (*compatNegotiatedSource, *compatNegotiationError) { return &offered, nil }
			got := 0
			if winner := compatVersionWithoutEncode(t.Context(), []compatNegotiatedSource{encoding(remux)}, []catalog.FileVersion{remux, candidate}, negotiate); winner != nil {
				got = winner.version.FileID
			}
			if got != tc.want {
				t.Fatalf("winner = %d, want %d", got, tc.want)
			}
		})
	}
}

// A stream index means nothing on another version: the same position can hold
// a commentary, and the video tracks before it can differ in number.
func TestCompatAudioIndexForVersion(t *testing.T) {
	base := catalog.FileVersion{FileID: 1, VideoTracks: []models.VideoTrack{{Codec: "h264"}}, AudioTracks: []models.AudioTrack{
		{Language: "en", Codec: "truehd", Channels: 8},
		{Language: "en", Codec: "ac3", Channels: 2, Title: "Director's Commentary"},
	}}
	sibling := catalog.FileVersion{FileID: 2, VideoTracks: []models.VideoTrack{{Codec: "h264"}, {Codec: "mjpeg"}}, AudioTracks: []models.AudioTrack{
		{Language: "en", Codec: "ac3", Channels: 2, Title: "Director's Commentary"},
		{Language: "en", Codec: "eac3", Channels: 6},
	}}
	if got := compatAudioIndexForVersion(base, sibling, 1); got != 3 {
		t.Fatalf("main track moved to stream %d, want 3 (the sibling's main track)", got)
	}
	if got := compatAudioIndexForVersion(base, sibling, 2); got != 2 {
		t.Fatalf("commentary moved to stream %d, want 2 (the sibling's commentary)", got)
	}
	if got := compatAudioIndexForVersion(base, base, 2); got != 2 {
		t.Fatalf("same version moved stream 2 to %d", got)
	}
}
