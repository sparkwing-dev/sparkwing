package runspec

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSpecWithoutCodeReencodesToTheSameBytes(t *testing.T) {
	old := []byte(`{"engine":{"version":"v1"},"args":{"a":"b"}}`)
	var resolved Resolved
	if err := json.Unmarshal(old, &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Code != nil {
		t.Fatalf("code = %+v", resolved.Code)
	}
	first, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	var again Resolved
	if err := json.Unmarshal(first, &again); err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) || bytes.Contains(first, []byte(`"code"`)) {
		t.Fatalf("%s\n%s", first, second)
	}
}

func TestCodeNameColumnsShowExactlyOneString(t *testing.T) {
	var missing *CodeName
	for _, tt := range []struct {
		code          *CodeName
		name, unknown string
	}{
		{missing, "", CodeBeforeNaming},
		{&CodeName{Name: "n", Measure: "m"}, "n", ""},
		{&CodeName{Unknown: "why"}, "", "why"},
	} {
		if name, unknown := tt.code.Columns(); name != tt.name || unknown != tt.unknown {
			t.Errorf("Columns(%+v) = %q, %q", tt.code, name, unknown)
		}
	}
}

func TestSealSpecWantsExactlyOneOfANameAndAReason(t *testing.T) {
	fixtureSpec := fixture(t)
	for label, tt := range map[string]struct {
		code   *CodeName
		sealed bool
	}{
		"none":     {sealed: true},
		"a name":   {code: &CodeName{Name: "n", Measure: "m"}, sealed: true},
		"a reason": {code: &CodeName{Unknown: "why"}, sealed: true},
		"both":     {code: &CodeName{Name: "n", Unknown: "why"}},
		"neither":  {code: &CodeName{}},
	} {
		resolved := fixtureSpec.Resolved
		resolved.Code = tt.code
		_, err := SealSpec(SealInput{Request: fixtureSpec.Request, Resolved: resolved, Plan: json.RawMessage(`{}`)})
		if tt.sealed && err != nil {
			t.Errorf("%s: %v", label, err)
		}
		if !tt.sealed && (err == nil || err.Error() != "resolved code name must be exactly one of a name and a reason") {
			t.Errorf("%s: %v", label, err)
		}
	}
	if CodeBeforeNaming != "the run's plan was sealed before code was named" {
		t.Errorf("reason of a run sealed before naming = %q", CodeBeforeNaming)
	}
}
