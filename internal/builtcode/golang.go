package builtcode

import (
	"debug/buildinfo"
	"strings"
)

// Go measures a program the installer has just compiled. cgo is the compile's
// CGO_ENABLED value; buildID returns what `go tool buildid` prints for program.
func Go(program, cgo string, buildID func() ([]byte, error)) Measured {
	if cgo != "0" {
		return Measured{Unknown: "CGO_ENABLED=" + cgo + ": the C compiler, headers and system linker cannot be named"}
	}
	out, err := buildID()
	if err != nil {
		return Measured{Unknown: "go tool buildid: " + err.Error()}
	}
	id := strings.TrimSpace(string(out))
	switch {
	case id == "":
		return Measured{Unknown: "go tool buildid printed no build ID for the compiled program"}
	case !validID(id):
		return Measured{Unknown: "go tool buildid printed a malformed build ID for the compiled program"}
	}
	return Measured{Measure: id, Host: host(program)}
}

func host(program string) string {
	info, err := buildinfo.ReadFile(program)
	if err != nil {
		return ""
	}
	goos, goarch, settings := "", "", ""
	for _, setting := range info.Settings {
		switch {
		case setting.Key == "GOOS":
			goos = setting.Value
		case setting.Key == "GOARCH":
			goarch = setting.Value
		case setting.Key == "-tags" || strings.HasPrefix(setting.Key, "GO"):
			settings += " " + setting.Key + "=" + setting.Value
		}
	}
	if goos == "" || goarch == "" {
		return ""
	}
	return info.GoVersion + " " + goos + "/" + goarch + settings
}
