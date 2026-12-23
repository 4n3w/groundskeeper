// Package controller runs UpdatePolicies: it opens their windows, plans each run, and takes the nodes through it one
// at a time behind the gates. So far only in dry run: it records what it would do and changes nothing on the nodes.
package controller

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // the image has no zoneinfo of its own

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// WindowAt says whether the window is open at now, and if so when today's opened and when it closes. Start and End
// are wall-clock times in the window's zone, so a window keeps its local hours across daylight-saving changes.
func WindowAt(w v1alpha1.Window, now time.Time) (start, end time.Time, open bool, err error) {
	loc := time.UTC
	if w.TimeZone != "" {
		if loc, err = time.LoadLocation(w.TimeZone); err != nil {
			return start, end, false, fmt.Errorf("window.timeZone %q: %w", w.TimeZone, err)
		}
	}
	sh, sm, err := clock(w.Start)
	if err != nil {
		return start, end, false, fmt.Errorf("window.start: %w", err)
	}
	eh, em, err := clock(w.End)
	if err != nil {
		return start, end, false, fmt.Errorf("window.end: %w", err)
	}
	if eh*60+em <= sh*60+sm {
		return start, end, false, fmt.Errorf("window.end %s must be after window.start %s, on the same day", w.End, w.Start)
	}
	t := now.In(loc)
	if len(w.Days) > 0 {
		today := false
		for _, d := range w.Days {
			key := strings.ToLower(strings.TrimSpace(d))
			if len(key) > 3 {
				key = key[:3] // Tuesday as well as Tue
			}
			wd, ok := dayNames[key]
			if !ok {
				return start, end, false, fmt.Errorf("window.days: %q isn't a day (Mon, Tue, ...)", d)
			}
			today = today || wd == t.Weekday()
		}
		if !today {
			return start, end, false, nil
		}
	}
	y, mo, d := t.Date()
	start = time.Date(y, mo, d, sh, sm, 0, 0, loc)
	end = time.Date(y, mo, d, eh, em, 0, 0, loc)
	return start, end, !t.Before(start) && t.Before(end), nil
}

func clock(s string) (h, m int, err error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, fmt.Errorf("%q isn't HH:MM", s)
	}
	return t.Hour(), t.Minute(), nil
}

// RunName is the run's for a policy's window that opened at start: the policy's name and the window's local date.
func RunName(policy string, start time.Time) string {
	return policy + "-" + start.Format("20060102")
}
