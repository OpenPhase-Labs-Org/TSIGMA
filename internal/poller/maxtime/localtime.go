package maxtime

import "time"

// stampLayout is the MaxTime local time stamp, MM-DD-YYYY HH:MM:SS.t, to
// the tenth of a second.
const stampLayout = "01-02-2006 15:04:05.0"

// parseWall parses a MaxTime stamp as a wall-clock reading. The result
// carries the wall fields in UTC; it is not yet an instant in any zone.
func parseWall(s string) (time.Time, error) {
	return time.ParseInLocation(stampLayout, s, time.UTC)
}

// offsetAt returns loc's UTC offset in seconds at instant t.
func offsetAt(t time.Time, loc *time.Location) int {
	_, off := t.In(loc).Zone()
	return off
}

// wallCandidates returns every instant whose local reading in loc is the
// wall clock w, earliest first. A repeated reading (the hour after a
// fall-back) has two; a reading inside a spring-forward gap has none.
func wallCandidates(w time.Time, loc *time.Location) []time.Time {
	probes := []time.Time{w.Add(-26 * time.Hour), w, w.Add(26 * time.Hour)}
	var out []time.Time
	seen := map[int]bool{}
	for _, p := range probes {
		off := offsetAt(p, loc)
		if seen[off] {
			continue
		}
		seen[off] = true
		inst := w.Add(-time.Duration(off) * time.Second)
		if offsetAt(inst, loc) != off {
			continue
		}
		out = append(out, inst)
	}
	if len(out) == 2 && out[1].Before(out[0]) {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

// fallBackAfter returns the first fall-back shift in loc (an instant where
// the UTC offset decreases) that is after from and at or before until.
func fallBackAfter(loc *time.Location, from, until time.Time) (time.Time, bool) {
	t := from
	for {
		_, end := t.In(loc).ZoneBounds()
		if end.IsZero() || end.After(until) || !end.After(t) {
			return time.Time{}, false
		}
		if offsetAt(end, loc) < offsetAt(t, loc) {
			return end, true
		}
		t = end
	}
}
