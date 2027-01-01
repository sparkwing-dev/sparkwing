package runspec

import (
	"encoding/json"
	"testing"
)

// TestStoredSealFieldsSurviveDecoding states that the fields a stored seal hashes and nothing
// reads come back byte for byte, so the seal still verifies.
func TestStoredSealFieldsSurviveDecoding(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		into         any
	}{
		{"request options", `{"no_memo":{"set":true,"value":true,"origin":{"layer":"flag","file":"","key":"no-memo"}}}`, &Options{}},
		{"job settings", `{"memo_ttl":{"set":true,"value":3600000000000,"origin":{"layer":"pipeline_code","file":"","key":"ttl"}}}`, &JobExecutionSettings{}},
		{"ceilings", `{"memo_ttl":{"set":true,"value":3600000000000,"origin":{"layer":"flag","file":"","key":"operator"}}}`, &Ceilings{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.stored), tc.into); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(tc.into)
			if err != nil {
				t.Fatal(err)
			}
			var want, got map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.stored), &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			for field, value := range want {
				if string(got[field]) != string(value) {
					t.Fatalf("%s came back as %s, want %s", field, got[field], value)
				}
			}
		})
	}
}
