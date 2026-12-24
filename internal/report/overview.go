package report

import (
	"context"
	"html/template"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/store"
)

// overviewCard is one commute on the Today page.
type overviewCard struct {
	ID         int64
	Name       string
	Route      string // only for signed-in users
	Times      string // when and which days
	Paused     string
	N          int
	Typical    float64 // median observed drive, minutes
	Best       *Recommendation
	Next       *nextView // when to leave on the commute's next trip, the card's lead number
	Live       *liveNow  // the drive at the moment, while the window is sampled
	Starts     string    // without drives: when the first is timed (see firstDrive)
	Spark      template.HTML
	WeekSavedM float64 // minutes a week saved against each day's worst slot
}

func (c overviewCard) TypicalFmt() string { return fmtMin(c.Typical) }

// overviewTotals sum all commutes for the line under the Today heading.
type overviewTotals struct {
	Saved float64 // minutes a week saved by leaving at each day's best time instead of its worst
}

func (t overviewTotals) SavedFmt() string { return fmtHours(t.Saved) }

// fmtHours is "6 h 20 min" for longer spans, else minutes.
func fmtHours(m float64) string {
	if m < 90 {
		return fmtMin(m)
	}
	h := int(m) / 60
	return strconv.Itoa(h) + " h " + strconv.Itoa(int(m)-h*60) + " min"
}

// overview fills the Today page: one card per commute and totals.
func (s *Server) overview(ctx context.Context, d *pageData, commutes []store.Commute, prov string, signedIn bool) error {
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	for _, cm := range commutes {
		obs, err := s.Store.Points(ctx, cm, prov, "observed")
		if err != nil {
			return err
		}
		obs, _ = cm.Workdays(obs)
		c := overviewCard{ID: cm.ID, Name: cm.Name, Times: scheduleText(cm),
			Paused: pausedReason(cfg, cm), N: len(obs), Spark: Sparkline(dailyMeans(obs, 30))}
		if signedIn {
			c.Route = routeText(cm)
		}
		var all []int
		for _, p := range obs {
			all = append(all, p.DurationS)
		}
		if len(all) > 0 {
			c.Typical = summarize(all).Median
		}
		var xs []string
		for _, x := range cm.SpanSlots(cfg.Step) {
			xs = append(xs, x.String())
		}
		days := append([]time.Weekday(nil), cm.Weekdays...)
		sort.Slice(days, func(i, j int) bool { return (days[i]+6)%7 < (days[j]+6)%7 })
		var recs []Recommendation
		for _, cv := range Curves(obs, days, xs) {
			rec, ok := Recommend(cv, targetOn(cm, cv.Weekday))
			if !ok {
				continue
			}
			recs = append(recs, rec)
			r := rec
			if c.Best == nil || r.Median < c.Best.Median {
				c.Best = &r
			}
			c.WeekSavedM += r.Worst - r.Median
		}
		c.Next = newNext(cm, recs, nil, now)
		c.Live = newLive(cm, obs, cfg.Step, now)
		if c.N == 0 {
			c.Starts = firstDrive(cfg, cm, now)
		}
		d.Samples += c.N
		d.noteDrives(obs, now)
		d.Totals.Saved += c.WeekSavedM // paused commutes count too: their data is still shown
		d.All = append(d.All, c)
	}
	// what is next comes first; commutes without a pick keep their order at the end
	sort.SliceStable(d.All, func(i, j int) bool {
		a, b := d.All[i].Next, d.All[j].Next
		if a == nil || b == nil {
			return a != nil
		}
		return a.At.Before(b.At)
	})
	return nil
}

// firstDrive says when a commute without drives is timed next: "today at 15:30", or "now" while its
// window is open; "" when it isn't sampled.
func firstDrive(cfg *config.Config, cm store.Commute, now time.Time) string {
	if cfg.Validate() != nil || pausedReason(cfg, cm) != "" {
		return ""
	}
	if n := nextSampling([]store.Commute{cm}, now); n != nil {
		return n.When
	}
	return ""
}

// soonTrips are the user's one-off trips of today and the next two days, for the first page.
func (s *Server) soonTrips(ctx context.Context, uid int64) []tripRow {
	loc := s.Live.Get().Location
	now := s.now().In(loc)
	trips, err := s.Store.TripsOf(ctx, uid)
	if err != nil {
		slog.Error("trips coming up", "err", err)
		return nil
	}
	var out []tripRow
	for _, t := range trips {
		day := t.Date(loc)
		if n := daysAhead(day, now); n < 0 || n > 2 || t.Window.To.On(day, loc).Before(now) {
			continue
		}
		out = append(out, s.tripRow(ctx, loc, t, now))
	}
	return out
}
