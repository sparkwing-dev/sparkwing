// Package repoautomation decides which GitHub trigger declarations repository automation accepts.
package repoautomation

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

// Validate reports the first push or pull_request declaration that makes repository automation skip the pipeline.
func Validate(on *projectconfig.Events) error {
	if push := on.Push; push != nil {
		if len(push.Paths) != 0 {
			return errors.New("on.push.paths is unsupported by repository automation")
		}
		if err := validatePatterns(push.Branches); err != nil {
			return fmt.Errorf("on.push.branches: %w", err)
		}
	}
	if pr := on.PullRequest; pr != nil {
		if err := validatePatterns(pr.Branches); err != nil {
			return fmt.Errorf("on.pull_request.branches: %w", err)
		}
		for _, action := range pr.Actions {
			if !slices.Contains([]string{"opened", "synchronize", "reopened", "closed", "ready_for_review"}, action) {
				return fmt.Errorf("on.pull_request.actions %q is unsupported by repository automation", action)
			}
		}
	}
	return nil
}

func validatePatterns(patterns []string) error {
	if len(patterns) > 10 {
		return errors.New("at most 10 branch patterns are supported")
	}
	for i, pattern := range patterns {
		if pattern == "" || len(pattern) > 128 {
			return fmt.Errorf("branch pattern %d is %d bytes; branch patterns must be 1 to 128 bytes", i+1, len(pattern))
		}
		if strings.Contains(pattern, "**") {
			return errors.New("recursive ** branch patterns are unsupported; use explicit branches or a single *")
		}
		if strings.HasPrefix(pattern, "!") {
			return errors.New("negative branch patterns are unsupported; list the branches to include")
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid branch pattern %q: %w", pattern, err)
		}
	}
	return nil
}
