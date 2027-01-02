package source_test

import (
	"context"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func TestAcquireRelaysTheMeasureThroughAPreparedArchive(t *testing.T) {
	const measure = `{"measure":"a/b/c/d","host":"go1 os/arch"}`
	f := newPreparedFixture(t, engineid.GoSDK)
	install := f.options.InstallSDK
	f.options.InstallSDK = func(ctx context.Context, resolved engine.Resolved, request engine.SDKInstallRequest) (engine.SDKCommand, error) {
		command, err := install(ctx, resolved, request)
		command.Code = []byte(measure)
		return command, err
	}
	acquire := func() {
		t.Helper()
		entry, err := source.Acquire(t.Context(), f.spec, f.options)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := entry.Close(); err != nil {
				t.Error(err)
			}
		}()
		if string(entry.Code) != measure {
			t.Fatalf("entry code = %s", entry.Code)
		}
	}
	acquire()
	f.spec.Engine = &f.resolver.resolved.Identity
	f.options.Prepared.Publish = false
	acquire()
	if f.installs != 1 {
		t.Fatalf("installs = %d; the second entry must be restored", f.installs)
	}
}
