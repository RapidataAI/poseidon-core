package memory

import "time"

// Lesson statuses. A lesson moves between open, live and retired by itself; promoted and dismissed are a person's word.
const (
	statusOpen      = "open"
	statusLive      = "live"
	statusRetired   = "retired"
	statusPromoted  = "promoted"
	statusDismissed = "dismissed"
)

// What an agent says of a lesson it was shown.
const (
	verdictHelped = "helped"
	verdictOff    = "off"
	verdictWrong  = "wrong"
)

const (
	// minPeople have to learn a lesson on their own before others see it, and have to object before it goes.
	minPeople = 2
	// unconfirmedFor is how long a live lesson lasts without anybody's agent saying it helped.
	unconfirmedFor = 60 * 24 * time.Hour
)

// evidence is what counts for a lesson since its last change of status, in people.
type evidence struct {
	Holders, Helped, Off, Wrong int64
	// ConfirmedAt is when its time to be found useful last started again.
	ConfirmedAt time.Time
}

// state is the part of a lesson that its evidence moves. FailedTrigger was shown for unrelated commands.
type state struct{ Status, Trigger, FailedTrigger, Reason string }

// next is where the evidence takes l; l itself when it stays.
func next(l state, e evidence, now time.Time) state {
	retired := func(why string) state { return state{statusRetired, l.Trigger, l.FailedTrigger, why} }
	switch {
	case l.Status == statusOpen && l.Trigger != "" && e.Holders >= minPeople:
		return state{statusLive, l.Trigger, l.FailedTrigger, ""}
	case l.Status != statusLive:
		return l
	case e.Wrong >= minPeople && e.Wrong >= e.Helped:
		return retired("agents that were shown it found it wrong")
	case e.Off >= minPeople && e.Off > e.Helped && l.FailedTrigger != "":
		return retired("shown for unrelated commands with two triggers")
	case e.Off >= minPeople && e.Off > e.Helped:
		return state{statusOpen, "", l.Trigger, "shown for unrelated commands: it needs another trigger"}
	case now.Sub(e.ConfirmedAt) >= unconfirmedFor:
		return retired("nobody's agent said it helped for 60 days")
	}
	return l
}
