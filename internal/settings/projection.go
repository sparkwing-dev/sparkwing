package settings

import (
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// projectOrigin retains file, key and line and rejects unknown source values.
// A sealed winner keeps its original origin; Run maps to LayerSealed only for raw run input.
func projectOrigin(origin Origin) (runspec.SettingOrigin, error) {
	layer, ok := originLayers[origin.Source]
	if !ok {
		return runspec.SettingOrigin{}, fmt.Errorf("unknown setting source %q", origin.Source)
	}
	return runspec.SettingOrigin{Layer: layer, File: origin.File, Key: origin.Key, Line: origin.Line}, nil
}

func fromOrigin(origin runspec.SettingOrigin) Origin {
	for source, layer := range originLayers {
		if layer == origin.Layer {
			return Origin{Source: source, File: origin.File, Key: origin.Key, Line: origin.Line}
		}
	}
	return Origin{File: origin.File, Key: origin.Key, Line: origin.Line}
}
