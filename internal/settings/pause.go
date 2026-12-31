package settings

import (
	"slices"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func pauseSetting(in Inputs) (runspec.Setting[runspec.PauseSelection], error) {
	if !in.Context.Submitter && !in.options(sourceRun).Pause.Set {
		return runspec.Setting[runspec.PauseSelection]{}, invalid("debug.pause", Origin{Source: sourceRun, Key: "debug.pause"}, "sealed setting is absent")
	}
	origin := runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "debug.pause"}
	out := runspec.PauseSelection{Before: declaration([]string{}, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "debug.pause.before"}), After: declaration([]string{}, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "debug.pause.after"}), OnFailure: declaration(false, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "debug.pause.on_failure"})}
	order := sources(in, "debug.pause")
	for i := len(order) - 1; i >= 0; i-- {
		setting := in.options(order[i]).Pause
		if !setting.Set {
			continue
		}
		origin = runOrigin(setting.Origin, order[i], "debug.pause")
		if setting.Value.Before.Set {
			out.Before = setting.Value.Before
			out.Before.Origin = nestedRunOrigin(out.Before.Origin, setting.Origin, order[i], "debug.pause.before")
			out.Before.Value = slices.Clone(out.Before.Value)
		}
		if setting.Value.After.Set {
			out.After = setting.Value.After
			out.After.Origin = nestedRunOrigin(out.After.Origin, setting.Origin, order[i], "debug.pause.after")
			out.After.Value = slices.Clone(out.After.Value)
		}
		if setting.Value.OnFailure.Set {
			out.OnFailure = setting.Value.OnFailure
			out.OnFailure.Origin = nestedRunOrigin(out.OnFailure.Origin, setting.Origin, order[i], "debug.pause.on_failure")
		}
	}
	for _, part := range []struct {
		key     string
		setting runspec.Setting[[]string]
	}{{"before", out.Before}, {"after", out.After}} {
		from := fromOrigin(part.setting.Origin)
		if from.Source == "" {
			return runspec.Setting[runspec.PauseSelection]{}, invalid("debug.pause."+part.key, from, "unknown setting origin")
		}
		if err := validNames("debug.pause."+part.key, part.setting.Value, from); err != nil {
			return runspec.Setting[runspec.PauseSelection]{}, err
		}
	}
	return declaration(out, origin), nil
}
