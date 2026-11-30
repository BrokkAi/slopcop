package reposize

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseReviewInclude(t *testing.T) {
	cases := []struct {
		name, config string
		want         []string
		wantErr      string
	}{
		{name: "none", config: "[check]\nexclude = [\"research/**\"]\n"},
		{name: "list", config: "[check]\nexclude = [\"research/**\"]\n\n[review]\ninclude = [\"research/**/*.py\", \"research/**/*.md\"]\n",
			want: []string{"research/**/*.py", "research/**/*.md"}},
		{name: "empty table", config: "[review]\n"},
		{name: "unparsable", config: "[review\ninclude = 1\n", wantErr: "does not parse"},
		{name: "misspelled key", config: "[review]\nincludes = [\"a\"]\n", wantErr: `unknown key "includes"`},
		{name: "not a list", config: "[review]\ninclude = \"research/**\"\n", wantErr: "must be a list"},
		{name: "not strings", config: "[review]\ninclude = [1]\n", wantErr: "must be a list"},
		{name: "empty pattern", config: "[review]\ninclude = [\"\"]\n", wantErr: "must be a list"},
		{name: "not a table", config: "review = 1\n", wantErr: "must be a table"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseReviewInclude([]byte(tc.config))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v; want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// A [review] table leaves the [check] the service reads as it was.
func TestReviewTableLeavesStrictCheckAlone(t *testing.T) {
	exclude, _, ok := strictCheck([]byte("[check]\nexclude = [\"research/**\"]\n\n[review]\ninclude = [\"research/**/*.py\"]\n"))
	if !ok || !reflect.DeepEqual(exclude, []string{"research/**"}) {
		t.Fatalf("strictCheck = %q, %v", exclude, ok)
	}
}
