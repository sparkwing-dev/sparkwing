package wingwire

import (
	"testing"

	"golang.org/x/mod/semver"
)

func TestReleasedProtocolFloors_NameReleasedMajorsInOrder(t *testing.T) {
	floors := ReleasedProtocolFloors()
	if len(floors) == 0 {
		t.Fatal("the floor table must name at least protocol 1")
	}
	for i, f := range floors {
		if f.Major != i+1 {
			t.Fatalf("floor %d is major %d; majors must run 1..n with no gaps", i, f.Major)
		}
		if !semver.IsValid(f.MinVersion) {
			t.Fatalf("floor for major %d is %q, which is not semver", f.Major, f.MinVersion)
		}
		if i > 0 && semver.Compare(f.MinVersion, floors[i-1].MinVersion) <= 0 {
			t.Fatalf("floor for major %d is %q, which does not sort above major %d's %q",
				f.Major, f.MinVersion, floors[i-1].Major, floors[i-1].MinVersion)
		}
	}
}

func TestMinVersionSpeaking_SortsEveryReleaseOntoTheRightSideOfAFloor(t *testing.T) {
	floors := ProtocolFloors{
		{Major: 1, MinVersion: "v0.0.0"},
		{Major: 2, MinVersion: "v0.22.0"},
		{Major: 3, MinVersion: "v0.30.0"},
	}
	floor, ok := floors.MinVersionSpeaking(3)
	if !ok {
		t.Fatal("MinVersionSpeaking(3) has no answer for a major the table carries")
	}
	below := []string{"v0.15.4", "v0.17.25", "v0.22.0", "v0.23.0", "v0.29.9", "v0.30.0-dev+1c4a5646"}
	atOrAbove := []string{"v0.30.0", "v0.31.2", "v1.0.0"}
	for _, v := range below {
		if semver.Compare(v, floor) >= 0 {
			t.Errorf("%q sorts at or above the protocol-3 floor %q; it speaks an older major", v, floor)
		}
	}
	for _, v := range atOrAbove {
		if semver.Compare(v, floor) < 0 {
			t.Errorf("%q sorts below the protocol-3 floor %q; it speaks protocol 3", v, floor)
		}
	}
}

func TestNewest_NamesTheHighestMajorTheTableCovers(t *testing.T) {
	floor, ok := ReleasedProtocolFloors().Newest()
	if !ok {
		t.Fatal("the shipped table has no newest row")
	}
	floors := ReleasedProtocolFloors()
	if want := floors[len(floors)-1]; floor != want {
		t.Fatalf("newest row = %+v, want %+v", floor, want)
	}
}

func TestNewest_HasNoAnswerForAnEmptyTable(t *testing.T) {
	if floor, ok := (ProtocolFloors{}).Newest(); ok {
		t.Fatalf("Newest() = %+v, true; an empty table covers no major", floor)
	}
}

func TestMinVersionSpeaking_NamesTheReleaseThatIntroducedAKnownMajor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		major int
		want  string
	}{
		{name: "major 2", major: 2, want: "v0.22.0"},
		{name: "major 4", major: 4, want: "v0.70.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ReleasedProtocolFloors().MinVersionSpeaking(tc.major)
			if !ok || got != tc.want {
				t.Fatalf("MinVersionSpeaking(%d) = %q, %v; want %q, true", tc.major, got, ok, tc.want)
			}
		})
	}
}

func TestReleasedProtocolFloors_EndAtTheMajorThisBuildSpeaks(t *testing.T) {
	newest, ok := ReleasedProtocolFloors().Newest()
	if !ok || newest.Major != ProtocolMajor {
		t.Fatalf("the newest row covers protocol %d and this build speaks %d; add a row naming the release that ships %d", newest.Major, ProtocolMajor, ProtocolMajor)
	}
}

func TestMinVersionSpeaking_HasNoAnswerForAMajorTheTablePredates(t *testing.T) {
	got, ok := ReleasedProtocolFloors().MinVersionSpeaking(ProtocolMajor + 1)
	if ok || got != "" {
		t.Fatalf("MinVersionSpeaking(%d) = %q, %v; want an empty string and false", ProtocolMajor+1, got, ok)
	}
}

func TestReleasedProtocolFloorsReturnsCopy(t *testing.T) {
	first := ReleasedProtocolFloors()
	original := first[0]
	t.Cleanup(func() { releasedProtocolFloors[0] = original })
	first[0].MinVersion = "changed"
	if ReleasedProtocolFloors()[0] != original {
		t.Fatal("caller changed process-wide protocol floors")
	}
}
