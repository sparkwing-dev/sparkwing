package builtcode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// Measured is one program's measurement: its build ID, or the reason it has none.
type Measured struct {
	Measure string `json:"measure,omitempty"`
	// Host is printed in failure messages.
	Host    string `json:"host,omitempty"`
	Unknown string `json:"unknown,omitempty"`
}

// TypeScript is the measure of every TypeScript pipeline.
func TypeScript() Measured {
	return Measured{Unknown: "TypeScript pipelines are not named yet"}
}

const (
	scheme     = "sparkwing code name 1"
	malformed  = "the program's measurement is malformed"
	changed    = "built code changed or cannot be confirmed: "
	maxIDBytes = 512 // safety: a build ID is about 90 bytes; the limit keeps a sealed spec small if a toolchain prints something else
)

// Decide returns the answer to seal for a run: a name made from the engine digest and the measure, or unknown with the reason. The result is non-nil.
func Decide(engine engineid.Identity, code json.RawMessage) *runspec.CodeName {
	unknown := func(reason string) *runspec.CodeName { return &runspec.CodeName{Unknown: reason} }
	if len(code) == 0 {
		return unknown(fmt.Sprintf("engine %s prepared this program without measuring it", engine.Version))
	}
	measured, ok := decode(code)
	switch {
	case !ok:
		return unknown(malformed)
	case measured.Unknown != "":
		reason, _, _ := strings.Cut(strings.TrimSpace(measured.Unknown), "\n")
		return unknown(reason)
	case engine.ManifestDigest == "":
		return unknown("the engine has no digest")
	}
	sum := sha256.Sum256([]byte(scheme + "\nengine " + engine.ManifestDigest + "\nmeasure go " + measured.Measure + "\n"))
	return &runspec.CodeName{Name: "code-" + hex.EncodeToString(sum[:]), Measure: measured.Measure, Host: measured.Host}
}

// Check returns an error containing 'changed' when code is not the measure sealed in a named run.
func Check(sealed *runspec.CodeName, code json.RawMessage) error {
	if sealed == nil || sealed.Name == "" {
		return nil
	}
	if len(code) == 0 {
		return errors.New(changed + "this host's engine prepared the program without measuring it")
	}
	measured, ok := decode(code)
	switch {
	case !ok:
		return errors.New(changed + malformed)
	case measured.Unknown != "":
		return errors.New(changed + measured.Unknown)
	case measured.Measure == sealed.Measure:
		return nil
	}
	message := "built code changed: this host's program is " + builtWith(measured.Measure, measured.Host) +
		", the run's program is " + builtWith(sealed.Measure, sealed.Host)
	switch {
	case measured.Host == "" || sealed.Host == "":
	case measured.Host != sealed.Host:
		message += "; the Go version, platform or build settings differ"
	default:
		message += "; the Go version, platform, tags and GO settings are the same, so the source, a dependency or another build flag differs"
	}
	return errors.New(message)
}

func builtWith(measure, host string) string {
	if host == "" {
		return measure
	}
	return measure + " built with " + host
}

func decode(code json.RawMessage) (Measured, bool) {
	var measured Measured
	if json.Unmarshal(code, &measured) != nil {
		return Measured{}, false
	}
	if measured.Unknown != "" {
		return measured, measured.Measure == ""
	}
	return measured, validID(measured.Measure)
}

func validID(id string) bool {
	parts := strings.Split(id, "/")
	return len(id) <= maxIDBytes && !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' }) &&
		len(parts) == 4 && !slices.Contains(parts, "")
}
