package builtcode

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

var nameForm = regexp.MustCompile(`^code-[0-9a-f]{64}$`)

func measured(t *testing.T, m Measured) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestDecide(t *testing.T) {
	engine := engineid.Identity{Version: "v1.2.3", ManifestDigest: "digest"}
	for name, tt := range map[string]struct {
		engine engineid.Identity
		code   json.RawMessage
		reason string
	}{
		"unmeasured":  {engine: engine, reason: "engine v1.2.3 prepared this program without measuring it"},
		"not JSON":    {engine: engine, code: json.RawMessage(`x`), reason: "the program's measurement is malformed"},
		"empty shape": {engine: engine, code: json.RawMessage(`{}`), reason: "the program's measurement is malformed"},
		"both shapes": {engine: engine, code: json.RawMessage(`{"measure":"a/b/c/d","unknown":"x"}`), reason: "the program's measurement is malformed"},
		"three parts": {engine: engine, code: json.RawMessage(`{"measure":"a/b/c"}`), reason: "the program's measurement is malformed"},
		"empty part":  {engine: engine, code: json.RawMessage(`{"measure":"a//c/d"}`), reason: "the program's measurement is malformed"},
		"space":       {engine: engine, code: json.RawMessage(`{"measure":"a/b c/d/e"}`), reason: "the program's measurement is malformed"},
		"too long":    {engine: engine, code: measured(t, Measured{Measure: "a/b/c/" + strings.Repeat("d", 512)}), reason: "the program's measurement is malformed"},
		"unknown":     {engine: engine, code: measured(t, Measured{Unknown: "cannot tell"}), reason: "cannot tell"},
		"two lines":   {engine: engine, code: measured(t, Measured{Unknown: "\ncannot tell\nmore detail\n"}), reason: "cannot tell"},
		"typescript":  {engine: engine, code: measured(t, TypeScript()), reason: "TypeScript pipelines are not named yet"},
		"no digest":   {engine: engineid.Identity{Version: "v1"}, code: measured(t, Measured{Measure: "a/b/c/d"}), reason: "the engine has no digest"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Decide(tt.engine, tt.code)
			if *got != (runspec.CodeName{Unknown: tt.reason}) {
				t.Fatalf("got %+v", got)
			}
		})
	}
	code := measured(t, Measured{Measure: "a/b/c/d", Host: "go1 os/arch"})
	got := Decide(engine, code)
	if !nameForm.MatchString(got.Name) || got.Measure != "a/b/c/d" || got.Host != "go1 os/arch" || got.Unknown != "" {
		t.Fatalf("got %+v", got)
	}
	if again := Decide(engine, measured(t, Measured{Measure: "a/b/c/d", Host: "another"})); again.Name != got.Name {
		t.Fatal("the host line is not part of a name")
	}
	if other := Decide(engineid.Identity{Version: "v1.2.3", ManifestDigest: "other"}, code); other.Name == got.Name {
		t.Fatal("the engine digest is part of a name")
	}
	if other := Decide(engine, measured(t, Measured{Measure: "a/b/c/e"})); other.Name == got.Name {
		t.Fatal("the measure is part of a name")
	}
}

func TestCheck(t *testing.T) {
	sealed := &runspec.CodeName{Name: "n", Measure: "a/b/c/d", Host: "go2 os/arch"}
	bare := &runspec.CodeName{Name: "n", Measure: "a/b/c/d"}
	candidate := measured(t, Measured{Measure: "a/b/c/e", Host: "go1 os/arch"})
	candidateBare := measured(t, Measured{Measure: "a/b/c/e"})
	const here, there = "built code changed: this host's program is a/b/c/e", ", the run's program is a/b/c/d"
	for name, tt := range map[string]struct {
		sealed *runspec.CodeName
		code   json.RawMessage
		want   string
	}{
		"before naming": {},
		"unknown run":   {sealed: &runspec.CodeName{Unknown: "why"}},
		"same":          {sealed: sealed, code: measured(t, Measured{Measure: "a/b/c/d", Host: "go1 os/arch"})},
		"unmeasured":    {sealed: sealed, want: "built code changed or cannot be confirmed: this host's engine prepared the program without measuring it"},
		"malformed":     {sealed: sealed, code: json.RawMessage(`{}`), want: "built code changed or cannot be confirmed: the program's measurement is malformed"},
		"unknown":       {sealed: sealed, code: measured(t, Measured{Unknown: "cannot tell"}), want: "built code changed or cannot be confirmed: cannot tell"},
		"hosts differ": {
			sealed: sealed, code: candidate,
			want: here + " built with go1 os/arch" + there + " built with go2 os/arch; the Go version, platform or build settings differ",
		},
		"hosts equal": {
			sealed: sealed, code: measured(t, Measured{Measure: "a/b/c/e", Host: "go2 os/arch"}),
			want: here + " built with go2 os/arch" + there + " built with go2 os/arch; the Go version, platform, tags and GO settings are the same, so the source, a dependency or another build flag differs",
		},
		"no host here":   {sealed: sealed, code: candidateBare, want: here + there + " built with go2 os/arch"},
		"no host sealed": {sealed: bare, code: candidate, want: here + " built with go1 os/arch" + there},
		"no host at all": {sealed: bare, code: candidateBare, want: here + there},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(tt.sealed, tt.code)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}
