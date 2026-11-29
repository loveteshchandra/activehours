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

// Package schedule answers one question: given a set of weekly windows and a
// moment in time, is that moment inside a window, and when does that next change?
// It knows nothing about Kubernetes.
package schedule

import (
	"fmt"
	"slices"
	"time"

	// Embed the timezone database so timezone names work in any container image.
	_ "time/tzdata"

	schedulingv1alpha1 "github.com/loveteshchandra/activehours/api/v1alpha1"
)

// lookaheadDays is how far ahead we lay out windows. Windows repeat weekly, so
// a little over one week always contains the next change, if there is one.
const lookaheadDays = 9

var weekdays = map[schedulingv1alpha1.Weekday]time.Weekday{
	"Sun": time.Sunday,
	"Mon": time.Monday,
	"Tue": time.Tuesday,
	"Wed": time.Wednesday,
	"Thu": time.Thursday,
	"Fri": time.Friday,
	"Sat": time.Saturday,
}

// interval is one concrete stretch of active time: [start, end).
type interval struct {
	start, end time.Time
}

// Evaluate reports whether now falls inside any window, and the time at which
// that answer next changes. next is the zero time if the answer never changes
// (for example when the windows cover the whole week).
func Evaluate(
	windows []schedulingv1alpha1.Window, timezone string, now time.Time,
) (active bool, next time.Time, err error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("unknown timezone %q: %w", timezone, err)
	}
	intervals, err := layOut(windows, now.In(loc))
	if err != nil {
		return false, time.Time{}, err
	}

	for _, iv := range intervals {
		if now.Before(iv.start) {
			// The next active stretch has not started yet.
			return false, iv.start, nil
		}
		if now.Before(iv.end) {
			if iv.end.Sub(now) > 8*24*time.Hour {
				// Active for more than a week ahead: the windows never close.
				return true, time.Time{}, nil
			}
			return true, iv.end, nil
		}
	}
	return false, time.Time{}, nil
}

// layOut turns the weekly windows into concrete, non-overlapping intervals
// around now, sorted by start time.
func layOut(windows []schedulingv1alpha1.Window, now time.Time) ([]interval, error) {
	var intervals []interval
	for _, w := range windows {
		startH, startM, err := parseClock(w.Start)
		if err != nil {
			return nil, err
		}
		endH, endM, err := parseClock(w.End)
		if err != nil {
			return nil, err
		}
		// A window whose end is not after its start closes on the following day.
		endDayOffset := 0
		if endH*60+endM <= startH*60+startM {
			endDayOffset = 1
		}

		days := make(map[time.Weekday]bool, len(w.Days))
		for _, d := range w.Days {
			wd, ok := weekdays[d]
			if !ok {
				return nil, fmt.Errorf("unknown day %q", d)
			}
			days[wd] = true
		}

		// Start from yesterday so an overnight window that began then is included.
		for offset := -1; offset <= lookaheadDays; offset++ {
			day := time.Date(now.Year(), now.Month(), now.Day()+offset, 0, 0, 0, 0, now.Location())
			if !days[day.Weekday()] {
				continue
			}
			intervals = append(intervals, interval{
				start: time.Date(day.Year(), day.Month(), day.Day(), startH, startM, 0, 0, now.Location()),
				end:   time.Date(day.Year(), day.Month(), day.Day()+endDayOffset, endH, endM, 0, 0, now.Location()),
			})
		}
	}

	slices.SortFunc(intervals, func(a, b interval) int { return a.start.Compare(b.start) })

	// Join intervals that overlap or touch, so back-to-back windows count as one.
	var merged []interval
	for _, iv := range intervals {
		if !iv.end.After(iv.start) {
			continue // can only happen across a clock change; nothing to keep
		}
		last := len(merged) - 1
		if last >= 0 && !iv.start.After(merged[last].end) {
			if iv.end.After(merged[last].end) {
				merged[last].end = iv.end
			}
			continue
		}
		merged = append(merged, iv)
	}
	return merged, nil
}

// parseClock reads a 24-hour "HH:MM" string.
func parseClock(s string) (hour, minute int, err error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid time %q, want HH:MM: %w", s, err)
	}
	return t.Hour(), t.Minute(), nil
}
