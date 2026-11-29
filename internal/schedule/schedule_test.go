/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package schedule

import (
	"testing"
	"time"

	schedulingv1alpha1 "github.com/loveteshchandra/activehours/api/v1alpha1"
)

type window = schedulingv1alpha1.Window
type weekday = schedulingv1alpha1.Weekday

const (
	utc      = "UTC"
	mon      = "Mon"
	nine     = "09:00"
	seven    = "19:00"
	midnight = "00:00"
	monTen   = "2026-11-30 10:00"
	monClose = "2026-11-30 19:00"
)

var (
	workdays = []weekday{mon, "Tue", "Wed", "Thu", "Fri"}
	allDays  = []weekday{mon, "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
)

// at builds a time from "2006-01-02 15:04" in the given timezone.
// 2026-11-30 is a Monday.
func at(t *testing.T, tz, s string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	out, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEvaluate(t *testing.T) {
	office := []window{{Days: workdays, Start: nine, End: seven}}
	night := []window{{Days: []weekday{mon}, Start: "22:00", End: "06:00"}}

	tests := []struct {
		name       string
		windows    []window
		tz         string
		now        string
		wantActive bool
		wantNext   string // empty means "never changes"
	}{
		{"before the window opens", office, utc, "2026-11-30 08:00", false, "2026-11-30 09:00"},
		{"exactly at opening time", office, utc, "2026-11-30 09:00", true, monClose},
		{"inside the window", office, utc, "2026-11-30 12:30", true, monClose},
		{"exactly at closing time", office, utc, monClose, false, "2026-12-01 09:00"},
		{"friday evening waits for monday", office, utc, "2026-12-04 20:00", false, "2026-12-07 09:00"},
		{"weekend", office, utc, "2026-12-05 12:00", false, "2026-12-07 09:00"},

		{"overnight window, before it opens", night, utc, "2026-11-30 21:00", false, "2026-11-30 22:00"},
		{"overnight window, same evening", night, utc, "2026-11-30 23:00", true, "2026-12-01 06:00"},
		{"overnight window, next morning", night, utc, "2026-12-01 05:00", true, "2026-12-01 06:00"},
		{"overnight window, after it closes", night, utc, "2026-12-01 07:00", false, "2026-12-07 22:00"},

		{"timezone is respected", office, "Asia/Kolkata", monTen, true, monClose},

		{
			"same start and end means a full day",
			[]window{{Days: []weekday{mon}, Start: midnight, End: midnight}},
			utc, "2026-11-30 15:00", true, "2026-12-01 00:00",
		},
		{
			"always on never changes",
			[]window{{Days: allDays, Start: midnight, End: midnight}},
			utc, "2026-11-30 15:00", true, "",
		},
		{
			"back-to-back windows count as one",
			[]window{
				{Days: []weekday{mon}, Start: nine, End: "12:00"},
				{Days: []weekday{mon}, Start: "12:00", End: "17:00"},
			},
			utc, monTen, true, "2026-11-30 17:00",
		},
		{
			"overlapping windows use the later end",
			[]window{
				{Days: []weekday{mon}, Start: nine, End: "13:00"},
				{Days: []weekday{mon}, Start: "11:00", End: "17:00"},
			},
			utc, monTen, true, "2026-11-30 17:00",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			active, next, err := Evaluate(tc.windows, tc.tz, at(t, tc.tz, tc.now))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if active != tc.wantActive {
				t.Errorf("active = %v, want %v", active, tc.wantActive)
			}
			if tc.wantNext == "" {
				if !next.IsZero() {
					t.Errorf("next = %v, want no change", next)
				}
				return
			}
			if want := at(t, tc.tz, tc.wantNext); !next.Equal(want) {
				t.Errorf("next = %v, want %v", next, want)
			}
		})
	}
}

func TestEvaluateUsesTheScheduleTimezoneNotTheClockTimezone(t *testing.T) {
	office := []window{{Days: workdays, Start: nine, End: seven}}
	// 05:00 UTC on Monday is 10:30 in India: inside the window there.
	now := at(t, utc, "2026-11-30 05:00")

	active, _, err := Evaluate(office, "Asia/Kolkata", now)
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		t.Error("want active when read in Asia/Kolkata")
	}

	active, _, err = Evaluate(office, utc, now)
	if err != nil {
		t.Fatal(err)
	}
	if active {
		t.Error("want inactive when read in UTC")
	}
}

func TestEvaluateRejectsBadInput(t *testing.T) {
	now := at(t, utc, "2026-11-30 12:00")
	good := []window{{Days: workdays, Start: nine, End: seven}}

	if _, _, err := Evaluate(good, "Mars/Olympus", now); err == nil {
		t.Error("want error for unknown timezone")
	}
	if _, _, err := Evaluate([]window{{Days: workdays, Start: "9am", End: seven}}, utc, now); err == nil {
		t.Error("want error for bad start time")
	}
	if _, _, err := Evaluate([]window{{Days: []weekday{"Funday"}, Start: nine, End: seven}}, utc, now); err == nil {
		t.Error("want error for unknown day")
	}
}
