//go:build unix

package main

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

func TestReadOnlyConnectWaitsWhileAControllerIsStarting(t *testing.T) {
	for name, hold := range map[string]func(string) (func(), error){
		"start claim": func(home string) (func(), error) {
			release, claimed, err := wingd.ClaimDaemonStart(home)
			if err == nil && !claimed {
				t.Fatal("the start claim was already held")
			}
			return release, err
		},
		"election lock": func(home string) (func(), error) {
			lock, err := wingd.AcquireControllerLock(home)
			if err != nil {
				return nil, err
			}
			return func() { _ = lock.Close() }, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("SPARKWING_HOME", home)
			synctest.Test(t, func(t *testing.T) {
				release, err := hold(home)
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					_, _, err := runningControllerOptions(t.Context(), "")
					done <- err
				}()
				synctest.Wait()
				select {
				case err := <-done:
					release()
					t.Fatalf("a read refused while another process was starting the controller: %v", err)
				default:
				}
				release()
				if err := <-done; err == nil || !strings.Contains(err.Error(), "no local controller is running for home "+home) {
					t.Fatalf("a read did not refuse once nothing was starting: %v", err)
				}
			})
		})
	}
}
