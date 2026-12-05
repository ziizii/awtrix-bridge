package apps

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ziizii/awtrix-bridge/internal/awtrix"
	"github.com/ziizii/awtrix-bridge/internal/ha"
)

// finishSlack: an HA timer that goes idle this close to its end has
// finished (HA and the bridge tick on their own seconds), not been
// cancelled.
const finishSlack = 2 * time.Second

// follow mirrors the HA timer (timer.entity) into the timer. The end time
// is kept here and counted down locally; HA is only read when its state
// changes: started, paused, resumed, changed, restarted, cancelled or
// finished. It returns the retained timer state to publish, if any.
func (a *timerApp) follow(st States, now time.Time) []Message {
	if a.cfg.Entity == "" || st == nil {
		return nil
	}
	s, ok := st.Get(a.cfg.Entity)
	if !ok {
		return nil
	}
	key := strings.Join([]string{s.State, attr(s, "finishes_at"), attr(s, "remaining"),
		attr(s, "duration"), attr(s, "last_transition")}, "|")
	if key == a.st.haKey {
		return nil
	}
	first := a.st.haKey == ""
	a.st.haKey = key

	want, ok := haTimer(s, now)
	if !ok {
		return nil // unavailable or unreadable: keep what runs
	}
	cur := a.st.t
	mine := cur.Running() && cur.Source == a.cfg.Entity
	if !want.Running() {
		switch {
		case !mine:
			return nil // not ours to stop (or already stopped)
		case attr(s, "last_transition") == "finished" && cur.Paused():
			want = awtrix.Timer{Start: now.Add(-cur.End.Sub(cur.Start)), End: now} // finished while paused
		case attr(s, "last_transition") == "finished" && now.Before(cur.End):
			want = awtrix.Timer{Start: cur.Start, End: now} // finished early
		case attr(s, "last_transition") == "cancelled", cur.Paused(), now.Before(cur.End.Add(-finishSlack)):
			// cancelled: clear it, no sound
		default:
			return nil // finished on time: ring and count up as usual
		}
		if want.Running() {
			want.Source = a.cfg.Entity
		}
	}
	if want.Running() {
		if mine {
			want.Back = cur.Back
		} else if a.st.active != "" && a.st.active != "timer" {
			want.Back = a.st.active
		} else {
			want.Back = cur.Back
		}
	}
	if want.Same(cur) {
		return nil
	}
	if want.Running() && !want.Paused() && !first {
		a.st.fresh = now // started, resumed or changed in HA: show it
	}
	if want.Back != "" {
		a.st.back = want.Back
	}
	a.st.t = want
	msg := event(a.topics.Timer, awtrix.TimerPayload(want))
	msg.Retain = true
	return []Message{msg}
}

// haTimer reads an HA timer state: running, paused (Left set), or idle
// (zero Timer). false means it can't be read.
func haTimer(s ha.State, now time.Time) (awtrix.Timer, bool) {
	dur, durOK := haDuration(attr(s, "duration"))
	switch s.State {
	case "active":
		end, err := time.Parse(time.RFC3339, attr(s, "finishes_at"))
		if err != nil {
			return awtrix.Timer{}, false
		}
		if !durOK || dur <= 0 {
			dur = end.Sub(now)
		}
		return awtrix.Timer{Start: end.Add(-dur), End: end, Source: s.EntityID}, true
	case "paused":
		left, ok := haDuration(attr(s, "remaining"))
		if !ok || left <= 0 {
			return awtrix.Timer{}, false
		}
		if !durOK || dur < left {
			dur = left
		}
		end := now.Add(left)
		return awtrix.Timer{Start: end.Add(-dur), End: end, Source: s.EntityID, Left: left.Seconds()}, true
	case "idle":
		return awtrix.Timer{}, true
	}
	return awtrix.Timer{}, false
}

// haDuration parses HA's timedelta text: "0:45:00", "1:02:03.500000",
// "1 day, 2:00:00".
func haDuration(v string) (time.Duration, bool) {
	var days int
	if i := strings.Index(v, ","); i >= 0 {
		f := strings.Fields(v[:i])
		if len(f) != 2 || !strings.HasPrefix(f[1], "day") {
			return 0, false
		}
		var err error
		if days, err = strconv.Atoi(f[0]); err != nil {
			return 0, false
		}
		v = strings.TrimSpace(v[i+1:])
	}
	p := strings.Split(v, ":")
	if len(p) != 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(p[0])
	m, err2 := strconv.Atoi(p[1])
	sec, err3 := strconv.ParseFloat(p[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, false
	}
	return time.Duration(days)*24*time.Hour + time.Duration(h)*time.Hour + time.Duration(m)*time.Minute +
		time.Duration(sec*float64(time.Second)), true
}

func attr(s ha.State, k string) string {
	switch v := s.Attributes[k].(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}
