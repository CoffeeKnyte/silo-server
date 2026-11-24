package playback

import "testing"

func TestMatchTextSubtitle(t *testing.T) {
	const pgs = "hdmv_pgs_subtitle"
	for _, tc := range []struct {
		name       string
		want       SubtitleChoice
		candidates []SubtitleChoice
		index      int
	}{
		{
			name: "SDH title matches a flagged sidecar over a plain one",
			want: SubtitleChoice{Language: "en", Title: "SDH", Codec: pgs},
			candidates: []SubtitleChoice{
				{Index: 1, Language: "eng", Codec: "srt"},
				{Index: 2, Language: "en", Codec: "srt", HearingImpaired: true},
			},
			index: 2,
		},
		{
			name:       "plain text stands in when no SDH variant exists",
			want:       SubtitleChoice{Language: "en", Title: "SDH", Codec: pgs},
			candidates: []SubtitleChoice{{Index: 4, Language: "en", Codec: "subrip"}},
			index:      4,
		},
		{
			name: "a full track never replaces forced dialog",
			want: SubtitleChoice{Language: "en", Forced: true, Codec: pgs},
			candidates: []SubtitleChoice{
				{Index: 1, Language: "en", Codec: "srt"},
				{Index: 2, Language: "en", Forced: true, Codec: "srt"},
			},
			index: 2,
		},
		{
			name:       "another language does not stand in",
			want:       SubtitleChoice{Language: "en", Codec: pgs},
			candidates: []SubtitleChoice{{Index: 1, Language: "ar", Codec: "srt"}},
			index:      -1,
		},
		{
			name:       "a bitmap does not stand in",
			want:       SubtitleChoice{Language: "en", Codec: pgs},
			candidates: []SubtitleChoice{{Index: 1, Language: "en", Codec: pgs}},
			index:      -1,
		},
		{
			name:       "an untagged track has nothing to match on",
			want:       SubtitleChoice{Codec: pgs},
			candidates: []SubtitleChoice{{Index: 1, Codec: "srt"}},
			index:      -1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchTextSubtitle(tc.want, tc.candidates); got != tc.index {
				t.Fatalf("index = %d, want %d", got, tc.index)
			}
		})
	}
}
