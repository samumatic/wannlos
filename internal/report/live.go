package report

import (
	"fmt"
	"math"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// liveNow is a commute's newest drive while its window is being sampled: how long it takes at the
// moment, and how that compares with the same start on earlier days.
type liveNow struct {
	Slot  string  // the start it was timed at: "07:10"
	Min   float64 // minutes
	Usual string  // "6 min longer than usual"; "" while too few earlier days are known
	Slow  bool    // clearly longer than usual
}

func (l liveNow) MinFmt() string { return fmtMin(l.Min) }

// usualDrives is how many earlier drives at the same weekday and start "usual" needs.
const usualDrives = 3

// newLive finds the drive timed last in obs (one provider's, any order); nil once it is older than
// one sampling interval, since by then it no longer says what the road is like now.
func newLive(cm store.Commute, obs []store.Point, step time.Duration, now time.Time) *liveNow {
	today, last := now.Format("2006-01-02"), store.Point{}
	for _, p := range obs {
		if p.LocalDate == today && p.Slot > last.Slot {
			last = p
		}
	}
	at, err := slots.ParseClock(last.Slot)
	if err != nil {
		return nil
	}
	// a minute or two for the answer itself to arrive
	if age := now.Sub(at.On(now, now.Location())); age < 0 || age > cm.Every(step)+2*time.Minute {
		return nil
	}
	l := &liveNow{Slot: last.Slot, Min: float64(last.DurationS) / 60}
	var before []int
	for _, p := range obs {
		if p.LocalDate < today && p.Weekday == last.Weekday && p.Slot == last.Slot {
			before = append(before, p.DurationS)
		}
	}
	if len(before) < usualDrives {
		return l
	}
	switch d := math.Round(l.Min - summarize(before).Median); {
	case d >= 2:
		l.Usual, l.Slow = fmt.Sprintf("%.0f min longer than usual", d), d >= 5
	case d <= -2:
		l.Usual = fmt.Sprintf("%.0f min quicker than usual", -d)
	default:
		l.Usual = "as usual"
	}
	return l
}
