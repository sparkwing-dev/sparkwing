package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func TestListedRunLineCarriesTheCodeAnswer(t *testing.T) {
	for _, tt := range []struct {
		run          controllerwire.RunDetail
		want, absent string
	}{
		{controllerwire.RunDetail{CodeName: "stored-name"}, `"code_name":"stored-name"`, "code_name_unknown"},
		{controllerwire.RunDetail{CodeNameUnknown: "stored reason"}, `"code_name_unknown":"stored reason"`, `"code_name":`},
	} {
		var out bytes.Buffer
		if err := writeListedRun(&out, tt.run, "json", false, ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tt.want) || strings.Contains(out.String(), tt.absent) {
			t.Fatalf("line = %s", out.String())
		}
	}
}
