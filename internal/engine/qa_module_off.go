//go:build !qatrust

package engine

import "github.com/sparkwing-dev/sparkwing/internal/engineid"

func QAModuleEnvironment(engineid.Pin, func(args ...string) ([]byte, error)) ([]string, error) {
	return nil, nil
}
