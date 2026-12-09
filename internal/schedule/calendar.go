// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package schedule

import (
	"fmt"
	"time"
	_ "time/tzdata"
)

// Frequency specifies how far apart recurrence periods are.
type Frequency string

const (
	// Daily runs at the selected local time every interval days.
	Daily Frequency = "daily"
	// Weekly runs on the anchor weekday every interval weeks.
	Weekly Frequency = "weekly"
	// Monthly runs on the anchor day every interval months, skipping months without that day.
	Monthly Frequency = "monthly"
)

// Spec describes a calendar rule in the site's IANA time zone.
type Spec struct {
	FirstDate string
	LocalTime string
	TimeZone  string
	Frequency Frequency
	Interval  int
}

// Occurrence is a UTC instant and its original local reporting date.
type Occurrence struct {
	Due  time.Time
	Date string
}

// Rule evaluates an immutable recurring calendar.
type Rule struct {
	spec   Spec
	anchor time.Time
	clock  time.Time
	zone   *time.Location
}

// New validates a calendar rule and loads its explicit time zone.
func New(spec Spec) (Rule, error) {
	anchor, err := time.Parse(time.DateOnly, spec.FirstDate)
	if err != nil || anchor.Year() < 1970 || anchor.Format(time.DateOnly) != spec.FirstDate {
		return Rule{}, fmt.Errorf("first date must be YYYY-MM-DD in or after 1970")
	}
	clock, err := time.Parse("15:04", spec.LocalTime)
	if err != nil || clock.Format("15:04") != spec.LocalTime {
		return Rule{}, fmt.Errorf("local time must be HH:MM")
	}
	if spec.TimeZone == "" || spec.TimeZone == "Local" {
		return Rule{}, fmt.Errorf("an explicit IANA time zone is required")
	}
	zone, err := time.LoadLocation(spec.TimeZone)
	if err != nil {
		return Rule{}, fmt.Errorf("load schedule time zone: %w", err)
	}
	if spec.Interval < 1 || spec.Interval > 366 {
		return Rule{}, fmt.Errorf("schedule interval must be between 1 and 366")
	}
	if spec.Frequency != Daily && spec.Frequency != Weekly && spec.Frequency != Monthly {
		return Rule{}, fmt.Errorf("unsupported schedule frequency")
	}
	return Rule{spec: spec, anchor: anchor, clock: clock, zone: zone}, nil
}

// LatestDue returns the most recent occurrence at or before now with a date after the supplied cursor.
// An empty cursor allows any due date starting with the anchor.
func (r Rule) LatestDue(now time.Time, afterDate string) (Occurrence, bool, error) {
	var after time.Time
	if afterDate != "" {
		var err error
		after, err = time.Parse(time.DateOnly, afterDate)
		if err != nil {
			return Occurrence{}, false, fmt.Errorf("invalid schedule cursor: %w", err)
		}
	}
	date := civilDate(now.In(r.zone))
	for index := r.periodOf(date); index >= 0; index-- {
		candidate, valid := r.dateFor(index)
		if !valid {
			continue
		}
		if !candidate.After(after) {
			break
		}
		due, valid := r.resolve(candidate)
		if valid && !due.After(now) {
			return Occurrence{Due: due, Date: candidate.Format(time.DateOnly)}, true, nil
		}
	}
	return Occurrence{}, false, nil
}

// Next returns the first occurrence strictly after the given instant.
func (r Rule) Next(after time.Time) (Occurrence, bool) {
	date := civilDate(after.In(r.zone))
	for index := max(0, r.periodOf(date)); ; index++ {
		candidate, valid := r.dateFor(index)
		if candidate.Year() > 9999 {
			return Occurrence{}, false
		}
		if !valid {
			continue
		}
		due, valid := r.resolve(candidate)
		if valid && due.After(after) {
			return Occurrence{Due: due, Date: candidate.Format(time.DateOnly)}, true
		}
	}
}

func (r Rule) periodOf(date time.Time) int {
	if date.Before(r.anchor) {
		return -1
	}
	if r.spec.Frequency == Monthly {
		months := (date.Year()-r.anchor.Year())*12 + int(date.Month()-r.anchor.Month())
		return months / r.spec.Interval
	}
	days := int((date.Unix() - r.anchor.Unix()) / 86400)
	return days / r.dayStride()
}

func (r Rule) dateFor(period int) (time.Time, bool) {
	if r.spec.Frequency == Monthly {
		month := r.anchor.AddDate(0, period*r.spec.Interval, 1-r.anchor.Day())
		candidate := month.AddDate(0, 0, r.anchor.Day()-1)
		return candidate, candidate.Month() == month.Month()
	}
	return r.anchor.AddDate(0, 0, period*r.dayStride()), true
}

func (r Rule) dayStride() int {
	if r.spec.Frequency == Weekly {
		return 7 * r.spec.Interval
	}
	return r.spec.Interval
}

func civilDate(value time.Time) time.Time {
	year, month, day := value.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func (r Rule) resolve(date time.Time) (time.Time, bool) {
	wall := date.Add(time.Duration(r.clock.Hour()*60+r.clock.Minute()) * time.Minute)

	// Try the offsets surrounding the requested civil time. Repeating times choose
	// the earlier instant, and gaps move forward to the first real minute that day.
	offsets := make(map[int]bool)
	start, end := wall.Add(-36*time.Hour), wall.Add(36*time.Hour)
	for at := start; at.Before(end); {
		local := at.In(r.zone)
		_, offset := local.Zone()
		offsets[offset] = true
		_, next := local.ZoneBounds()
		if next.IsZero() || !next.After(at) {
			break
		}
		at = next
	}

	limit := date.AddDate(0, 0, 1)
	for candidate := wall; candidate.Before(limit); candidate = candidate.Add(time.Minute) {
		var earliest time.Time
		for offset := range offsets {
			instant := candidate.Add(-time.Duration(offset) * time.Second)
			local := instant.In(r.zone)
			_, actualOffset := local.Zone()
			if actualOffset == offset && (earliest.IsZero() || instant.Before(earliest)) {
				earliest = instant
			}
		}
		if !earliest.IsZero() {
			return earliest, true
		}
	}
	return time.Time{}, false
}
