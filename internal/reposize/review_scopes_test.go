package reposize

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseReview(t *testing.T) {
	cases := []struct {
		name, config string
		want         Review
		wantErr      string
	}{
		{name: "none", config: "[check]\nexclude = [\"research/**\"]\n"},
		// A config from before non_code reads as it did.
		{name: "include only", config: "[check]\nexclude = [\"research/**\"]\n\n[review]\ninclude = [\"research/**/*.py\", \"research/**/*.md\"]\n",
			want: Review{Include: []string{"research/**/*.py", "research/**/*.md"}}},
		{name: "non_code only", config: "[check]\nexclude = [\"docs/**\"]\n\n[review]\nnon_code = [\"docs/**\", \"!docs/public/**\"]\n",
			want: Review{NonCode: []string{"docs/**", "!docs/public/**"}}},
		{name: "both", config: "[review]\nnon_code = [\"docs/**\"]\ninclude = [\"research/**/*.py\"]\n",
			want: Review{NonCode: []string{"docs/**"}, Include: []string{"research/**/*.py"}}},
		{name: "empty table", config: "[review]\n"},
		{name: "unparsable", config: "[review\ninclude = 1\n", wantErr: "does not parse"},
		{name: "misspelled key", config: "[review]\nincludes = [\"a\"]\n", wantErr: `unknown key "includes"; its keys are non_code and include`},
		{name: "not a list", config: "[review]\ninclude = \"research/**\"\n", wantErr: "must be a list"},
		{name: "not strings", config: "[review]\ninclude = [1]\n", wantErr: "must be a list"},
		{name: "empty pattern", config: "[review]\ninclude = [\"\"]\n", wantErr: "must be a list"},
		{name: "not a table", config: "review = 1\n", wantErr: "must be a table"},
		{name: "non_code not a list", config: "[review]\nnon_code = \"docs/**\"\n", wantErr: "[review] non_code must be a list of gitignore lines"},
		{name: "non_code empty line", config: "[review]\nnon_code = [\"\"]\n", wantErr: "[review] non_code must be a list"},
		{name: "non_code blank line", config: "[review]\nnon_code = [\"  \"]\n", wantErr: "must not hold a blank line"},
		{name: "non_code comment", config: "[review]\nnon_code = [\"#docs\"]\n", wantErr: "starts with #"},
		{name: "non_code two lines", config: "[review]\nnon_code = [\"docs/**\\nsrc/**\"]\n", wantErr: "control character"},
		{name: "non_code too long", config: "[review]\nnon_code = [\"" + strings.Repeat("d", 257) + "\"]\n", wantErr: "at most 256"},
		{name: "non_code too many", config: "[review]\nnon_code = [" + strings.Repeat("\"docs/**\", ", 65) + "]\n", wantErr: "at most 64"},
		// One line in two scopes is refused whatever a change touches.
		{name: "line in two scopes", config: "[review]\nnon_code = [\"docs/**\"]\ninclude = [\"docs/**\"]\n",
			wantErr: `"docs/**" is in both [review] non_code and [review] include`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseReview([]byte(tc.config))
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

// A key this slopcop does not read is the one failure a caller can tell from
// a malformed table, since the file may be written for a newer slopcop. Its
// text is the one the bare error had.
func TestUnknownReviewKeyIsATypedError(t *testing.T) {
	_, err := parseReview([]byte("[review]\nnon_code = [\"docs/**\"]\nfuture_key = true\n"))
	var unknown *UnknownKeyError
	if !errors.As(err, &unknown) || unknown.Key != "future_key" {
		t.Fatalf("err = %v; want an UnknownKeyError for future_key", err)
	}
	want := `.slopcop/config.toml: [review] has unknown key "future_key"; its keys are non_code and include. If a newer slopcop added the key, update slopcop`
	if err.Error() != want || !strings.HasPrefix(want, unknown.Statement()) {
		t.Errorf("err = %q, statement = %q; want %q", err, unknown.Statement(), want)
	}
	// A table this slopcop reads but refuses is not one a newer slopcop
	// would take.
	for _, config := range []string{"[review]\ninclude = 1\n", "review = 1\n", "[review\n"} {
		if _, err := parseReview([]byte(config)); err == nil || errors.As(err, &unknown) {
			t.Errorf("%q: err = %v; want an error that is not an UnknownKeyError", config, err)
		}
	}
}

// A [review] table, with either key, leaves the [check] the service reads as
// it was: the service parses [check] alone and refuses a key it does not
// know there, which is why the review's scopes are not [check] keys.
func TestReviewTableLeavesStrictCheckAlone(t *testing.T) {
	for _, review := range []string{"include = [\"research/**/*.py\"]", "non_code = [\"research/**/*.md\"]"} {
		exclude, _, ok := strictCheck([]byte("[check]\nexclude = [\"research/**\"]\n\n[review]\n" + review + "\n"))
		if !ok || !reflect.DeepEqual(exclude, []string{"research/**"}) {
			t.Fatalf("%s: strictCheck = %q, %v", review, exclude, ok)
		}
	}
	if _, _, ok := strictCheck([]byte("[check]\nexclude = [\"docs/**\"]\nnon_code = [\"docs/**\"]\n")); ok {
		t.Fatal("strictCheck read a [check] with a key the service refuses")
	}
}
