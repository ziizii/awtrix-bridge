package apps

import (
	"testing"
	"time"

	"github.com/ziizii/awtrix-bridge/internal/awtrix"
	"github.com/ziizii/awtrix-bridge/internal/config"
	"github.com/ziizii/awtrix-bridge/internal/ha"
)

type haStates map[string]ha.State

func (h haStates) Get(id string) (ha.State, bool) { s, ok := h[id]; return s, ok }

const tvTimer = "timer.tv"

func haState(state string, attrs map[string]any) haStates {
	return haStates{tvTimer: {EntityID: tvTimer, State: state, Attributes: attrs}}
}

func TestHATimerFollow(t *testing.T) {
	now := time.Date(2026, 12, 5, 19, 0, 0, 0, time.UTC)
	a := &timerApp{topics: topics, cfg: config.Timer{Entity: tvTimer, Melody: "ding", HoldAfter: config.Duration(time.Minute)}}
	a.SetActive("temp_out")
	const app, sw, state = "awtrix/cmd/apps/pushed/timer", "awtrix/cmd/apps/switch", "awtrix-bridge/timer"
	byTopic := func(msgs []Message) map[string]Message {
		out := map[string]Message{}
		for _, m := range msgs {
			out[m.Topic] = m
		}
		return out
	}
	idle := haState("idle", map[string]any{"duration": "0:10:00", "remaining": "0:10:00", "last_transition": "cancelled"})
	a.Render(idle, now) // first sight: nothing to follow

	// Started in HA: the same end, published retained, clock switches to it.
	end := now.Add(10 * time.Minute)
	active := haState("active", map[string]any{"duration": "0:10:00", "finishes_at": end.Format(time.RFC3339), "remaining": "0:10:00", "last_transition": "started"})
	m := byTopic(a.Render(active, now))
	if c := m[state]; !c.Retain || !awtrix.ParseTimer(c.Payload).End.Equal(end) {
		t.Fatalf("not published: %+v", m)
	}
	if string(m[sw].Payload) != `{"fast":true,"name":"timer"}` {
		t.Errorf("no switch: %v", m)
	}
	if p := decode(t, m[app].Payload); p["text"] != "10:00" {
		t.Errorf("start %v", p)
	}
	// Counted locally; HA unchanged means nothing re-published.
	m = byTopic(a.Render(active, now.Add(61*time.Second)))
	if _, ok := m[state]; ok {
		t.Errorf("republished unchanged")
	}
	if p := decode(t, m[app].Payload); p["text"] != "8:59" {
		t.Errorf("tick %v", p)
	}
	// Our own retained echo changes nothing.
	a.SetTimer(a.Timer())
	if _, ok := byTopic(a.Render(active, now.Add(62*time.Second)))[state]; ok {
		t.Errorf("echo republished")
	}

	// Paused with 7:30 left: frozen.
	paused := haState("paused", map[string]any{"duration": "0:10:00", "remaining": "0:07:30", "last_transition": "paused"})
	a.Render(paused, now.Add(150*time.Second))
	if !a.Timer().Paused() {
		t.Fatalf("not paused: %+v", a.Timer())
	}
	for _, s := range []int{151, 600, 900} { // past the old end: no ring
		m = byTopic(a.Render(paused, now.Add(time.Duration(s)*time.Second)))
		if p := decode(t, m[app].Payload); p["text"] != "7:30" || p["progress"] != 25.0 {
			t.Errorf("paused at %ds: %v", s, p)
		}
		if _, ok := m["snd"]; ok {
			t.Errorf("rang while paused")
		}
	}
	a.SetTimer(a.Timer()) // echo of a paused state
	if _, ok := byTopic(a.Render(paused, now.Add(901*time.Second)))[state]; ok {
		t.Errorf("paused echo republished")
	}

	// Resumed at +1000s: ends 7:30 later.
	resumeAt := now.Add(1000 * time.Second)
	end2 := resumeAt.Add(450 * time.Second)
	resumed := haState("active", map[string]any{"duration": "0:10:00", "finishes_at": end2.Format(time.RFC3339), "remaining": "0:07:30", "last_transition": "started"})
	m = byTopic(a.Render(resumed, resumeAt))
	if p := decode(t, m[app].Payload); p["text"] != "7:30" || !a.Timer().End.Equal(end2) {
		t.Errorf("resumed %v %+v", p, a.Timer())
	}

	// Finishes on time: HA goes idle, the clock rings and counts up.
	done := haState("idle", map[string]any{"duration": "0:10:00", "remaining": "0:10:00", "last_transition": "finished"})
	m = byTopic(a.Render(done, end2))
	if _, ok := m["snd"]; !ok {
		t.Errorf("no ring at end: %v", m)
	}
	if p := decode(t, a.Render(done, end2.Add(5*time.Second))[0].Payload); p["text"] != "+0:05" {
		t.Errorf("count-up %v", p)
	}
	// Then back to where it was.
	m = byTopic(a.Render(done, end2.Add(61*time.Second)))
	if string(m[sw].Payload) != `{"fast":true,"name":"temp_out"}` {
		t.Errorf("switch back %v", m)
	}
}

func TestHATimerCancelAndChange(t *testing.T) {
	now := time.Date(2026, 12, 5, 19, 0, 0, 0, time.UTC)
	a := &timerApp{topics: topics, cfg: config.Timer{Entity: tvTimer, Melody: "ding", HoldAfter: config.Duration(time.Minute)}}
	at := func(d time.Duration, dur string) haStates {
		return haState("active", map[string]any{"duration": dur, "finishes_at": now.Add(d).Format(time.RFC3339), "last_transition": "started"})
	}
	a.Render(at(10*time.Minute, "0:10:00"), now)

	// Restarted / changed to 45 min.
	a.Render(at(45*time.Minute, "0:45:00"), now.Add(time.Minute))
	if got := a.Timer(); !got.End.Equal(now.Add(45*time.Minute)) || got.End.Sub(got.Start) != 45*time.Minute {
		t.Errorf("changed %+v", got)
	}

	// Cancelled: cleared, no sound.
	msgs := a.Render(haState("idle", map[string]any{"duration": "0:45:00", "last_transition": "cancelled"}), now.Add(2*time.Minute))
	if a.Timer().Running() {
		t.Errorf("still running")
	}
	for _, m := range msgs {
		if m.Topic == "snd" {
			t.Errorf("rang on cancel")
		}
	}

	// timer.finish early: ends now and rings.
	a.Render(at(30*time.Minute, "0:30:00"), now.Add(3*time.Minute))
	rang := false
	for _, m := range a.Render(haState("idle", map[string]any{"duration": "0:30:00", "last_transition": "finished"}), now.Add(4*time.Minute)) {
		rang = rang || m.Topic == "snd"
	}
	if !rang {
		t.Errorf("early finish did not ring")
	}

	// A timer started in the admin UI is not stopped by an idle HA timer.
	b := &timerApp{topics: topics, cfg: config.Timer{Entity: tvTimer}}
	b.SetTimer(awtrix.Timer{Start: now, End: now.Add(time.Hour)})
	b.Render(haState("idle", map[string]any{"last_transition": "cancelled"}), now)
	if !b.Timer().Running() {
		t.Errorf("UI timer stopped by HA")
	}
}

func TestHADuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"0:45:00": 45 * time.Minute, "1:02:03.500000": time.Hour + 2*time.Minute + 3500*time.Millisecond,
		"1 day, 2:00:00": 26 * time.Hour, "2 days, 0:00:01": 48*time.Hour + time.Second,
	} {
		if got, ok := haDuration(in); !ok || got != want {
			t.Errorf("%q = %v %v", in, got, ok)
		}
	}
	if _, ok := haDuration("bogus"); ok {
		t.Errorf("bogus parsed")
	}
}
