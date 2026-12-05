package store

import (
	"bytes"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// safety: retain one plaintext spec per sync. Every caller still reads the row
// in its own transaction and can reuse a decode only for the same exact bytes.
type launcherSpecRead struct {
	team Team
	run  string
	raw  []byte
	spec runspec.Spec
}

func (r *launcherSpecRead) matches(team Team, run string, raw []byte) bool {
	return r.raw != nil && r.team == team && r.run == run && bytes.Equal(r.raw, raw)
}

// safety: the ownership scan discards dst because its fields can alias the cached spec.
func (r *launcherSpecRead) remember(s *Store, team Team, run string, raw []byte, dst *runspec.Spec) error {
	if r.matches(team, run, raw) {
		*dst = r.spec
		return nil
	}
	*r = launcherSpecRead{}
	sealed, err := decodeRunSpecWithEnvelope(s, team, run, raw, dst)
	if err != nil {
		return err
	}
	if !sealed {
		*r = launcherSpecRead{team: team, run: run, raw: bytes.Clone(raw), spec: *dst}
	}
	return nil
}

func (r *launcherSpecRead) take(s *Store, team Team, run string, raw []byte, dst *runspec.Spec) error {
	if r.matches(team, run, raw) {
		*dst = r.spec
		// safety: the returned award must not share mutable spec fields with another award.
		*r = launcherSpecRead{}
		return nil
	}
	return decodeRunSpec(s, team, run, raw, dst)
}
