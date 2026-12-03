package reposize

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Bounds on [review] non_code, the ones the service puts on [check] exclude,
// whose syntax it shares.
const (
	maxNonCodePatterns     = 64
	maxNonCodePatternBytes = 256
)

// Review is the [review] table of a .slopcop/config.toml: what the local
// reviewers read of the paths .bifrostignore or [check] exclude keeps out of
// the static check, and how. A path neither list names is read by no one.
// The hosted policies never read [review], so the table only ever widens the
// review, and a change may set it for itself.
type Review struct {
	// NonCode is the non-code review scope: documentation and other prose
	// the reviewers read for accuracy and clarity instead of bugs. Its lines
	// are gitignore lines, as [check] exclude is written, so a line means
	// the same paths in both lists.
	NonCode []string
	// Include is paths and globs the reviewers read as code.
	Include []string
}

// Empty reports whether the table brings nothing into the review.
func (r Review) Empty() bool { return len(r.NonCode) == 0 && len(r.Include) == 0 }

// UnknownKeyError is a [review] table with a key this slopcop does not read.
// The file may be well formed and written for a newer slopcop, which no other
// failure to read it can mean, so a caller can look for a newer release.
type UnknownKeyError struct {
	// Key is the key this slopcop does not read.
	Key string
}

// Statement names the key and the ones [review] takes, and stops short of
// saying why the key is unknown, which a caller that looked can say itself.
func (e *UnknownKeyError) Statement() string {
	return fmt.Sprintf("%s: [review] has unknown key %q; its keys are non_code and include", configPath, e.Key)
}

func (e *UnknownKeyError) Error() string {
	return e.Statement() + ". If a newer slopcop added the key, update slopcop"
}

// ReviewScopes is the [review] table of tree's root .slopcop/config.toml,
// empty when tree sets none. A file over the size the service reads or that
// does not parse, or a [review] table the CLI cannot read, is an error, so
// none of them quietly reviews less, even in a check that never reaches the
// service.
func ReviewScopes(ctx context.Context, root, tree string) (Review, error) {
	content, err := treeConfig(ctx, root, tree)
	if err != nil || len(content) == 0 {
		return Review{}, err
	}
	if len(content) > maxConfigBytes {
		return Review{}, fmt.Errorf("%s is over %d KiB", configPath, maxConfigBytes>>10)
	}
	return parseReview(content)
}

func parseReview(config []byte) (Review, error) {
	var document map[string]any
	if _, err := toml.Decode(string(config), &document); err != nil {
		return Review{}, fmt.Errorf("%s does not parse: %v", configPath, err)
	}
	section, present := document["review"]
	if !present {
		return Review{}, nil
	}
	table, isTable := section.(map[string]any)
	if !isTable {
		return Review{}, fmt.Errorf("%s: [review] must be a table", configPath)
	}
	var review Review
	// Sorted, so a table with two mistakes always names the same one.
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		switch key {
		case "include":
			list, err := stringList(table[key], "include", "repository-relative paths or globs")
			if err != nil {
				return Review{}, err
			}
			review.Include = list
		case "non_code":
			list, err := stringList(table[key], "non_code", "gitignore lines, as [check] exclude is written")
			if err != nil {
				return Review{}, err
			}
			if len(list) > maxNonCodePatterns {
				return Review{}, fmt.Errorf("%s: [review] non_code has %d lines; it takes at most %d", configPath, len(list), maxNonCodePatterns)
			}
			for _, line := range list {
				if err := nonCodeLine(line); err != nil {
					return Review{}, err
				}
			}
			review.NonCode = list
		default:
			return Review{}, &UnknownKeyError{Key: key}
		}
	}
	// A line in both lists puts the same paths in two scopes whatever
	// changes; a path only the two lists' different lines both match is
	// refused when a change touches it.
	for _, line := range review.NonCode {
		if slices.Contains(review.Include, line) {
			return Review{}, fmt.Errorf("%s: %q is in both [review] non_code and [review] include; a path is reviewed as documentation or as code, so list it under one", configPath, line)
		}
	}
	return review, nil
}

// stringList reads one [review] list of nonempty strings.
func stringList(value any, key, holds string) ([]string, error) {
	invalid := fmt.Errorf("%s: [review] %s must be a list of %s", configPath, key, holds)
	list, isList := value.([]any)
	if !isList {
		return nil, invalid
	}
	var items []string
	for _, item := range list {
		text, isString := item.(string)
		if !isString || text == "" {
			return nil, invalid
		}
		items = append(items, text)
	}
	return items, nil
}

// nonCodeLine refuses what a gitignore file would not read as one pattern:
// a blank line, a comment, or a line break that would smuggle in another.
func nonCodeLine(line string) error {
	switch {
	case strings.TrimSpace(line) == "":
		return fmt.Errorf("%s: [review] non_code must not hold a blank line", configPath)
	case strings.HasPrefix(line, "#"):
		return fmt.Errorf("%s: [review] non_code line %q starts with #, which a gitignore line reads as a comment; write \\# for a path that starts with #", configPath, line)
	case len(line) > maxNonCodePatternBytes:
		return fmt.Errorf("%s: a [review] non_code line is %d bytes; a line may be at most %d", configPath, len(line), maxNonCodePatternBytes)
	case strings.ContainsFunc(line, unicode.IsControl):
		return fmt.Errorf("%s: [review] non_code line %q contains a control character", configPath, line)
	}
	return nil
}
