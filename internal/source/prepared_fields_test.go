package source

import (
	"reflect"
	"testing"
)

func TestSamePreparedSourceCoversEverySpecField(t *testing.T) {
	if got := reflect.TypeFor[Spec]().NumField(); got != 11 {
		t.Fatalf("Spec has %d fields; update samePreparedSource (and preparedSource) for the new field, then this count", got)
	}
}
