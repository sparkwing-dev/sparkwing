package cronspec_test

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
)

func TestOverrideCronErrorNamesFieldAndExample(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cron string
		want string
	}{
		{"61 * * * *", "minute field"},
		{"0 24 * * *", "hour field"},
		{"0 0 32 * *", "day-of-month field"},
		{"0 0 * 13 *", "month field"},
		{"0 0 * * 8", "day-of-week field"},
		{"* * * *", "expected five fields"},
		{"@bogus", "unknown alias"},
	} {
		t.Run(tc.cron, func(t *testing.T) {
			err := (cronspec.Override{Cron: &tc.cron}).Validate()
			if err == nil {
				t.Fatal("invalid cron accepted")
			}
			for _, want := range []string{"cron", tc.want, `example: "0 * * * *"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want %q", err, want)
				}
			}
		})
	}
	cron := "0 * * * *"
	if err := (cronspec.Override{Cron: &cron}).Validate(); err != nil {
		t.Fatalf("suggested example refused: %v", err)
	}
}

func TestOverrideTimeZoneErrorNamesTheValue(t *testing.T) {
	t.Parallel()
	tz := "America/Denvr"
	err := (cronspec.Override{TZ: &tz}).Validate()
	if want := `invalid schedule time zone "America/Denvr"; use an IANA name such as America/Denver, or local`; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestOverrideCatchUpBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		catchUp string
		want    string
	}{
		{"0s", ""},
		{"2m", ""},
		{"24h", ""},
		{"-1s", `catch-up must be a duration between 2m and 24h, got "-1s"; use 0s to turn catch-up off`},
		{"1s", `catch-up must be a duration between 2m and 24h, got "1s"; use 0s to turn catch-up off`},
		{"1m59s", `catch-up must be a duration between 2m and 24h, got "1m59s"; use 0s to turn catch-up off`},
		{"24h1s", `catch-up must be a duration between 2m and 24h, got "24h1s"; use 0s to turn catch-up off`},
		{"soon", `catch-up must be a duration between 2m and 24h, got "soon"; use 0s to turn catch-up off`},
	} {
		t.Run(tc.catchUp, func(t *testing.T) {
			got := ""
			if err := (cronspec.Override{CatchUp: &tc.catchUp}).Validate(); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
}
