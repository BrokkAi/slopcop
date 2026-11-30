package reposize

import (
	"context"
	"fmt"

	"github.com/BurntSushi/toml"
)

// ReviewInclude is the [review] include list of tree's root
// .slopcop/config.toml: paths and globs the local reviewers read although
// .bifrostignore or [check] exclude keeps them out of checks. The hosted
// policies never read [review], so the list only ever widens the review,
// and a change may set it for itself. It is nil when tree sets none. A file
// over the size the service reads or that does not parse, or a [review]
// table the CLI cannot read, is an error, so none of them quietly reviews
// less, even in a check that never reaches the service.
func ReviewInclude(ctx context.Context, root, tree string) ([]string, error) {
	content, err := treeConfig(ctx, root, tree)
	if err != nil || len(content) == 0 {
		return nil, err
	}
	if len(content) > maxConfigBytes {
		return nil, fmt.Errorf("%s is over %d KiB", configPath, maxConfigBytes>>10)
	}
	return parseReviewInclude(content)
}

func parseReviewInclude(config []byte) ([]string, error) {
	var document map[string]any
	if _, err := toml.Decode(string(config), &document); err != nil {
		return nil, fmt.Errorf("%s does not parse: %v", configPath, err)
	}
	section, present := document["review"]
	if !present {
		return nil, nil
	}
	review, isTable := section.(map[string]any)
	if !isTable {
		return nil, fmt.Errorf("%s: [review] must be a table", configPath)
	}
	var include []string
	for key, value := range review {
		if key != "include" {
			return nil, fmt.Errorf("%s: [review] has unknown key %q; the only key is include", configPath, key)
		}
		list, isList := value.([]any)
		if !isList {
			return nil, fmt.Errorf("%s: [review] include must be a list of repository-relative paths or globs", configPath)
		}
		for _, item := range list {
			pattern, isString := item.(string)
			if !isString || pattern == "" {
				return nil, fmt.Errorf("%s: [review] include must be a list of repository-relative paths or globs", configPath)
			}
			include = append(include, pattern)
		}
	}
	return include, nil
}
