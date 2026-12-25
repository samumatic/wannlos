package report

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/collector"
	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/holidays"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// Trips are one-off drives: planned once, forecast again as the day comes closer, checked live on
// the day (collector/trips.go runs the checks). These pages list them, plan new ones and show one.

var (
	tripsPage = parse("trips.tmpl")
	tripPage  = parse("trip.tmpl")
)

// savedPlace is a place offered in a trip's address boxes before anything is typed: the user's
// favourite places first, then the ends of their commutes.
type savedPlace struct {
	Name  string  `json:"name,omitempty"` // a favourite's name, like Home; "" for a commute's end
	Label string  `json:"label"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
}

type tripRow struct {
	ID              int64
	Wd, Date        string // "Sun", "13 Dec"
	Name, Route     string
	Holiday         string
	Leave, Dur      string // the latest forecast's best start and drive time; "" before the first check
	State, StateCls string
	Small           string
}

type tripsView struct {
	shell
	EditID         int64 // the trip being changed; 0 = planning a new one
	Name           string
	Origin, Dest   addrView
	Day, From, To  string
	EveryMin       int
	EveryOpts      []int
	Saved          []savedPlace
	MinDay, MaxDay string
	Holidays       map[string]string // public holidays in reach, by date (see tripHolidays)
	Errors         map[string]string
	Upcoming, Done []tripRow
	Full           bool   // the account has as many upcoming trips as allowed
	NoKey          bool   // no traffic key: nothing can be checked
	Room           string // "Today: 112 of 150 Google requests used."
	Refine         int    // starts a forecast adds around the quickest
	RefineOver     int    // minutes: only when the starts are further apart than this
	MaxTrips       int
	DaysAhead      int
	Deleted        string // the trip just deleted
}

// tripsGet shows the user's trips and the form to plan one; ?like=ID fills it from an earlier trip,
// with &back for the way back.
func (s *Server) tripsGet(w http.ResponseWriter, r *http.Request) {
	var form *tripsView
	if id, err := strconv.ParseInt(r.URL.Query().Get("like"), 10, 64); err == nil {
		if t, err := s.Store.TripOf(r.Context(), uid(r), id); err == nil {
			form = tripLike(t, r.URL.Query().Has("back"), s.now().In(s.Live.Get().Location))
		}
	}
	s.renderTrips(w, r, http.StatusOK, form)
}

// tripLike is the form for a new trip like t: the same places, window and interval on the next such
// weekday. The way back swaps the places and stays on t's day while that is still ahead.
func tripLike(t store.Trip, back bool, now time.Time) *tripsView {
	f := &tripsView{Name: t.Name, From: t.Window.From.String(), To: t.Window.To.String(), EveryMin: int(t.Every() / time.Minute),
		Origin: newAddr("origin", "Start", t.Origin, t.OriginLabel), Dest: newAddr("dest", "Destination", t.Destination, t.DestinationLabel)}
	if back || f.Name == tripRoute(store.Trip{OriginLabel: placeLabel(f.Origin), DestinationLabel: placeLabel(f.Dest)}) {
		f.Name = "" // named after its places
	}
	day := t.Date(now.Location())
	if back {
		f.Origin, f.Dest = newAddr("origin", "Start", t.Destination, t.DestinationLabel), newAddr("dest", "Destination", t.Origin, t.OriginLabel)
		if daysAhead(day, now) < 0 {
			day = now.AddDate(0, 0, 1)
		}
	} else {
		day = now.AddDate(0, 0, 1+(int(day.Weekday()-now.Weekday())+6)%7)
	}
	f.Day = day.Format("2006-01-02")
	return f
}

// tripEditGet shows the form filled with one of the user's trips.
func (s *Server) tripEditGet(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := s.Store.TripOf(r.Context(), uid(r), id)
	if errors.Is(err, store.ErrNoTrip) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	s.renderTrips(w, r, http.StatusOK, &tripsView{EditID: t.ID, Name: t.Name, Day: t.Day,
		From: t.Window.From.String(), To: t.Window.To.String(), EveryMin: int(t.Every() / time.Minute),
		Origin: newAddr("origin", "Start", t.Origin, t.OriginLabel), Dest: newAddr("dest", "Destination", t.Destination, t.DestinationLabel)})
}

func (s *Server) renderTrips(w http.ResponseWriter, r *http.Request, code int, form *tripsView) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	v := tripsView{shell: s.frame(r, "trips"), Refine: collector.TripRefineMax, RefineOver: int(collector.TripRefine / time.Minute),
		MaxTrips: collector.TripsPerUser, DaysAhead: collector.TripDaysAhead, EveryOpts: collector.TripEvery,
		MinDay: now.Format("2006-01-02"), MaxDay: now.AddDate(0, 0, collector.TripDaysAhead).Format("2006-01-02"),
		Deleted: r.URL.Query().Get("deleted"), NoKey: cfg.Validate() != nil, EveryMin: store.TripEveryDefault, Day: now.AddDate(0, 0, 1).Format("2006-01-02"),
		From: "09:00", To: "12:00", Origin: newAddr("origin", "Start", "", ""), Dest: newAddr("dest", "Destination", "", "")}
	if form != nil {
		v.EditID, v.Name, v.Origin, v.Dest, v.Errors = form.EditID, form.Name, form.Origin, form.Dest, form.Errors
		v.Day, v.From, v.To, v.EveryMin = form.Day, form.From, form.To, form.EveryMin
	}
	v.Holidays = tripHolidays(v.Origin.Coords, v.Dest.Coords, now)
	if v.EditID != 0 {
		v.Base = "../../" // the form sits at /trips/{id}/edit
	}
	saved, err := s.savedPlaces(ctx, uid(r))
	if err != nil {
		slog.Error("trips", "err", err)
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	v.Saved = saved
	trips, err := s.Store.TripsOf(ctx, uid(r))
	if err != nil {
		slog.Error("trips", "err", err)
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	upcoming := 0
	for _, t := range trips {
		if t.Day >= now.Format("2006-01-02") {
			upcoming++
		}
		if v.EditID != 0 {
			continue // the edit form shows no lists
		}
		row := s.tripRow(ctx, cfg.Location, t, now)
		if t.Day >= now.Format("2006-01-02") {
			v.Upcoming = append(v.Upcoming, row)
		} else {
			v.Done = append(v.Done, row)
		}
	}
	for i, j := 0, len(v.Done)-1; i < j; i, j = i+1, j-1 { // newest first
		v.Done[i], v.Done[j] = v.Done[j], v.Done[i]
	}
	v.Full = upcoming >= collector.TripsPerUser && v.EditID == 0
	v.Room = s.roomText(ctx, now)
	render(w, tripsPage, code, v)
}

// tripHolidays are the public holidays the day picker marks, by date: those at either end of the
// drive, or the nationwide ones while an end is still open and none is known to be in Germany.
func tripHolidays(origin, dest string, now time.Time) map[string]string {
	cal, out := holidays.Route(origin, dest), map[string]string{}
	for i := 0; i <= collector.TripDaysAhead; i++ {
		day := now.AddDate(0, 0, i).Format("2006-01-02")
		h := cal.HolidayOn(day)
		if len(cal.States) == 0 && (origin == "" || dest == "") {
			h = holidays.Nationwide(day)
		}
		if h != "" {
			out[day] = h
		}
	}
	return out
}

// tripHolidaysJSON answers the day picker once a start or destination was picked.
func (s *Server) tripHolidaysJSON(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	writeJSON(w, http.StatusOK, tripHolidays(q.Get("origin"), q.Get("dest"), s.now().In(s.Live.Get().Location)))
}

// savedPlaces are the places a trip's address boxes offer: favourites, then the commutes' ends,
// each spot once.
func (s *Server) savedPlaces(ctx context.Context, uid int64) ([]savedPlace, error) {
	favs, err := s.Store.PlacesOf(ctx, uid)
	if err != nil {
		return nil, err
	}
	commutes, err := s.Store.CommutesOf(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := []savedPlace{}
	seen := map[string]bool{}
	add := func(name, coords, label string) {
		lat, lon, ok := provider.ParseLatLon(coords)
		key := fmt.Sprintf("%.5f,%.5f", lat, lon) // the same spot, however it was written
		if !ok || seen[key] {
			return
		}
		seen[key] = true
		if label == "" {
			label = coords
		}
		out = append(out, savedPlace{Name: name, Label: label, Lat: lat, Lon: lon})
	}
	for _, p := range favs {
		add(p.Name, p.Coords, p.Label)
	}
	for _, c := range commutes {
		add("", c.Origin, c.OriginLabel)
		add("", c.Destination, c.DestinationLabel)
	}
	return out, nil
}

// roomText says how much of the providers' daily allowance is used today.
func (s *Server) roomText(ctx context.Context, now time.Time) string {
	cfg := s.Live.Get()
	used, err := s.Store.CallsOn(ctx, now.Format("2006-01-02"))
	if err != nil {
		return ""
	}
	var parts []string
	for _, p := range s.providers(cfg) {
		parts = append(parts, fmt.Sprintf("%d of %d %s", used[p.Name()], collector.Cap(cfg, p.Name()), providerName(p.Name())))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Used today: " + strings.Join(parts, ", ") + " requests."
}

// tripRow sums a trip up for the list.
func (s *Server) tripRow(ctx context.Context, loc *time.Location, t store.Trip, now time.Time) tripRow {
	d := t.Date(loc)
	row := tripRow{ID: t.ID, Wd: d.Format("Mon"), Date: d.Format("2 Jan"), Name: t.Name, Route: tripRoute(t),
		Holiday: holidays.Route(t.Origin, t.Destination).Holiday(d)}
	xs, err := s.Store.TripSamples(ctx, t.ID)
	if err != nil {
		return row
	}
	a := analyse(xs)
	past := t.Day < now.Format("2006-01-02")
	switch {
	case a.Latest == nil && past:
		row.State = "Not checked"
	case a.Latest == nil:
		row.State, row.Small = "Waiting", "first check within a minute"
		if t.Note != "" {
			row.State, row.StateCls, row.Small = "Held back", "badge--warning", "waits for tomorrow's requests"
		}
	default:
		best := a.Latest.Best()
		row.Leave, row.Dur = best.String(), fmtMin(a.Latest.Min[best])
		row.State, row.StateCls = "Forecast", "badge--info"
		if a.Changed() != "" {
			row.State, row.StateCls = "Changed", "badge--warning"
		}
		if acc := a.Accuracy(); past && acc != nil {
			row.State, row.StateCls = acc.Badge(), "badge--success"
			if acc.Off() >= 10 {
				row.StateCls = "badge--warning"
			}
			row.Dur = "live " + fmtMin(acc.Live)
		}
		row.Small = fmt.Sprintf("%d requests", len(xs))
		if !past {
			if next := nextCheck(s.Live.Get(), t, now); next != "" {
				row.Small = "next check " + next
			}
		}
	}
	return row
}

func tripRoute(t store.Trip) string {
	from, to := t.OriginLabel, t.DestinationLabel
	if from == "" {
		from = "Start"
	}
	if to == "" {
		to = "Destination"
	}
	return from + " → " + to
}

// nextCheck names when the next check of t runs, "" when none is left.
func nextCheck(cfg *config.Config, t store.Trip, now time.Time) string {
	for _, ch := range collector.PlanTrip(cfg, t) {
		switch {
		case ch.Kind == "forecast" && ch.At.After(now) && ch.At.After(t.LastCheck):
			return checkWhen(ch.At, now)
		case ch.Kind == "live" && ch.End.After(now):
			if ch.At.After(now) {
				return checkWhen(ch.At, now)
			}
			return "live, every " + fmtMin(t.Every().Minutes())
		}
	}
	return ""
}

// checkWhen is a check time as seen from now: "today 03:00", "tomorrow 03:00", "Sat 03:00".
func checkWhen(at, now time.Time) string {
	switch daysAhead(at, now) {
	case 0:
		return "today " + at.Format("15:04")
	case 1:
		return "tomorrow " + at.Format("15:04")
	}
	return at.Format("Mon 2 Jan, 15:04")
}

// tripsPost plans a trip between two places.
func (s *Server) tripsPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, f := s.readTrip(r)
	trips, err := s.Store.TripsOf(ctx, uid(r))
	if err != nil {
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	today := s.now().In(s.Live.Get().Location).Format("2006-01-02")
	n := 0
	for _, x := range trips {
		if x.Day >= today {
			n++
		}
	}
	if n >= collector.TripsPerUser {
		f.Errors["full"] = fmt.Sprintf("You have %d trips coming up, the most at a time. Delete one first.", n)
	}
	if len(f.Errors) > 0 {
		s.renderTrips(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	t.Created = s.now()
	tid, err := s.Store.CreateTrip(ctx, t)
	if err != nil {
		slog.Error("create trip", "err", err)
		http.Error(w, "saving the trip failed", http.StatusInternalServerError)
		return
	}
	s.nudgeTrips()
	http.Redirect(w, r, "trips/"+strconv.FormatInt(tid, 10), http.StatusSeeOther)
}

// tripPost saves changes to one of the user's trips. A change to its places, day, window or
// interval starts it over with a new forecast; a new name alone keeps what it learned.
func (s *Server) tripPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	old, err := s.Store.TripOf(ctx, uid(r), id)
	if errors.Is(err, store.ErrNoTrip) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	t, f := s.readTrip(r)
	f.EditID = id
	if len(f.Errors) > 0 {
		s.renderTrips(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	t.ID, t.Created = id, old.Created
	fresh := t.Origin != old.Origin || t.Destination != old.Destination || t.Day != old.Day || t.Window != old.Window || t.Every() != old.Every()
	if fresh {
		t.Created = s.now()
	}
	if err := s.Store.UpdateTrip(ctx, t, fresh); err != nil {
		slog.Error("update trip", "err", err)
		http.Error(w, "saving the trip failed", http.StatusInternalServerError)
		return
	}
	if fresh {
		s.nudgeTrips()
	}
	http.Redirect(w, r, strconv.FormatInt(id, 10), http.StatusSeeOther) // /trips/{id}
}

// nudgeTrips has the collector start a just-planned trip's forecast now, not on the next minute.
func (s *Server) nudgeTrips() {
	if s.NudgeTrips != nil {
		s.NudgeTrips()
	}
}

// readTrip reads and checks the trip form. Places are read the way the commute form reads them: a
// picked suggestion keeps its spot, anything typed is looked up. The form comes back with what was
// typed and the errors, to show again.
func (s *Server) readTrip(r *http.Request) (store.Trip, *tripsView) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	fv := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	f := &tripsView{Name: fv("name"), Day: fv("day"), From: fv("from"), To: fv("to"), Errors: map[string]string{}}
	t := store.Trip{UserID: uid(r)}
	if len([]rune(f.Name)) > 80 {
		f.Errors["name"] = "Keep the name to 80 characters."
	}
	f.EveryMin, _ = strconv.Atoi(fv("every"))
	if !slices.Contains(collector.TripEvery, f.EveryMin) {
		f.Errors["every"] = "Pick how often to check."
		f.EveryMin = store.TripEveryDefault
	}
	t.EveryMin = f.EveryMin

	boxes := []struct {
		view       *addrView
		dst, label *string
	}{{&f.Origin, &t.Origin, &t.OriginLabel}, {&f.Dest, &t.Destination, &t.DestinationLabel}}
	f.Origin, f.Dest = newAddr("origin", "Start", "", ""), newAddr("dest", "Destination", "", "")
	searchers := s.userSearchers(r)
	for _, b := range boxes {
		q := fv(b.view.Name + "_q")
		b.view.Query = q
		if q == "" {
			b.view.Error = "Enter an address or pick a suggestion."
		} else if coords, label, _, err := resolveAddress(ctx, searchers, q, fv(b.view.Name+"_coords"), fv(b.view.Name+"_label"), "", ""); err != nil {
			b.view.Error = err.Error()
		} else {
			*b.dst, *b.label = coords, label
			*b.view = newAddr(b.view.Name, b.view.Title, coords, label)
		}
	}
	if f.Origin.Error == "" && f.Dest.Error == "" && t.Origin == t.Destination {
		f.Dest.Error = "Start and destination are the same place."
	}
	for _, b := range boxes {
		if b.view.Error != "" {
			f.Errors[b.view.Name] = b.view.Error
		}
	}
	// along a commute: its roadworks show on the trip page
	if cs, err := s.Store.CommutesOf(ctx, uid(r)); err == nil && t.Origin != "" {
		for _, c := range cs {
			if c.Origin == t.Origin && c.Destination == t.Destination {
				t.CommuteID = c.ID
				break
			}
		}
	}
	t.Name = f.Name
	if t.Name == "" {
		t.Name = tripRoute(store.Trip{OriginLabel: placeLabel(f.Origin), DestinationLabel: placeLabel(f.Dest)})
	}

	day, err := time.ParseInLocation("2006-01-02", f.Day, cfg.Location)
	today := now.Format("2006-01-02")
	switch {
	case err != nil:
		f.Errors["day"] = "Pick a day."
	case f.Day < today:
		f.Errors["day"] = "Pick today or a day ahead."
	case day.After(now.AddDate(0, 0, collector.TripDaysAhead)):
		f.Errors["day"] = fmt.Sprintf("Pick a day in the next %d days: traffic forecasts don't reach further.", collector.TripDaysAhead)
	}
	w8, err := slots.ParseWindow(f.From + "-" + f.To)
	switch {
	case err != nil || w8.To <= w8.From:
		f.Errors["window"] = "Give a start and a later end, like 12:00 and 21:00."
	case time.Duration(w8.To-w8.From)*time.Minute > collector.TripMaxWindow:
		f.Errors["window"] = fmt.Sprintf("Keep the window to %d hours or less.", int(collector.TripMaxWindow.Hours()))
	case f.Day == today && !w8.To.On(day, cfg.Location).After(now.Add(t.Every())):
		f.Errors["window"] = "That window is over or about to end today."
	}
	t.Day, t.Window = f.Day, w8
	return t, f
}

// placesPost saves a favourite place picked in the trip form (its ☆), and answers in JSON.
func (s *Server) placesPost(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	coords := strings.TrimSpace(r.PostFormValue("coords"))
	label := strings.TrimSpace(r.PostFormValue("label"))
	errs := map[string]string{}
	favs, err := s.Store.PlacesOf(r.Context(), uid(r))
	if err != nil {
		http.Error(w, "places failed", http.StatusInternalServerError)
		return
	}
	_, _, ok := provider.ParseLatLon(coords)
	switch {
	case name == "" || len([]rune(name)) > 40:
		errs["fav"] = "Give the favourite a name of up to 40 characters."
	case !ok:
		errs["fav"] = "Pick the place from the suggestions first."
	case len(favs) >= maxFavs:
		errs["fav"] = fmt.Sprintf("You have %d favourites, the most. Remove one first.", len(favs))
	}
	for _, f := range favs {
		if strings.EqualFold(f.Name, name) {
			errs["fav"] = "You have a favourite called " + f.Name + " already."
		}
	}
	if len(errs) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": errs["fav"]})
		return
	}
	id, err := s.Store.CreatePlace(r.Context(), store.Place{UserID: uid(r), Name: name, Coords: coords, Label: label})
	if err != nil {
		slog.Error("create place", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Saving the place failed."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": name})
}

// maxFavs is how many favourite places one account may keep.
const maxFavs = 20

// placeDelete removes one of the user's favourite places.
func (s *Server) placeDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.Store.DeletePlace(r.Context(), uid(r), id); errors.Is(err, store.ErrNoPlace) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, "removing the place failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "../../profile?done="+url.QueryEscape("Favourite removed")+"#places", http.StatusSeeOther)
}

// tripDelete removes one of the user's trips.
func (s *Server) tripDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := s.Store.TripOf(r.Context(), uid(r), id)
	if err == nil {
		err = s.Store.DeleteTrip(r.Context(), uid(r), id)
	}
	if err != nil {
		if errors.Is(err, store.ErrNoTrip) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "deleting failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "../../trips?"+url.Values{"deleted": {t.Name}}.Encode(), http.StatusSeeOther)
}

// ---- one trip ----

type tripCheckRow struct {
	When, What string
	Done       bool
}

type tripFact struct {
	Term string
	Text template.HTML // built from clock times and numbers only
}

type tripDetail struct {
	shell
	T         store.Trip
	State     string // what the page shows, as tripState; the page reloads when it changes
	Poll      int    // seconds between the page's checks for news; 0 = none (the trip is over)
	Progress  tripProgress
	Heading   string
	Route     string
	Chips     []headChip
	F         *forecast // the latest forecast; nil before the first answer
	AskedAt   string
	Source    string
	Best      string
	Arrive    string
	Lead      template.HTML // built from clock times and numbers only
	Moved     bool
	Facts     []tripFact
	Changed   string
	Chart     template.HTML
	Legend    []legendItem
	Checks    []tripCheckRow
	Note      string
	Waiting   bool // no answer yet, a check is coming
	Past      bool
	Live      int // live answers so far
	CallsUsed int
	CallsPlan int
}

func (s *Server) tripGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := s.Store.TripOf(ctx, uid(r), id)
	if errors.Is(err, store.ErrNoTrip) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	xs, err := s.Store.TripSamples(ctx, t.ID)
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	v := tripDetail{shell: s.frame(r, "trips"), T: t, Route: tripRoute(t), Note: t.Note, CallsUsed: len(xs)}
	v.Base = "../"
	day := t.Date(cfg.Location)
	v.Heading = day.Format("Mon 2 Jan") + " · " + t.Name
	v.Title = "Trips"
	v.Past = t.Day < now.Format("2006-01-02")
	v.Chips = append(v.Chips, headChip{"clock", t.Window.From.String() + "–" + t.Window.To.String()})
	v.Chips = append(v.Chips, headChip{"calendar-stats", day.Format("Monday") + ", " + relDay(day, now)})
	if h := holidays.Route(t.Origin, t.Destination).Holiday(day); h != "" {
		v.Chips = append(v.Chips, headChip{"flag", h + " · public holiday"})
	}
	if t.CommuteID != 0 {
		if wk := s.routeWorks(ctx, t.CommuteID, now); wk != "" && !strings.HasPrefix(wk, "None") {
			v.Chips = append(v.Chips, headChip{"barrier-block", "Roadworks: " + strings.ToLower(wk[:1]) + wk[1:]})
		}
	}
	for _, ch := range collector.PlanTrip(cfg, t) {
		v.CallsPlan += ch.Calls
	}
	v.Progress = tripProgressOf(cfg, t, xs, now)
	shown := xs
	if v.Progress.Phase == "running" {
		// the headline and chart show the last finished forecast; the running one draws in as it comes
		shown = settled(xs, t)
	}
	a := analyse(shown)
	v.Live = len(a.Live)
	if f := a.Latest; f != nil {
		v.F = f
		best := f.Best()
		bm := f.Min[best]
		v.AskedAt = checkAsked(f.At.In(cfg.Location), now)
		v.Source = providerName(f.Provider)
		v.Best = best.String()
		v.Arrive = best.On(day, cfg.Location).Add(time.Duration(bm * float64(time.Minute))).Format("15:04")
		v.Lead = template.HTML(fmt.Sprintf("Arrive about <b>%s</b>, <b>%s</b> on the road", v.Arrive, fmtMin(bm)))
		if worst := f.Worst(); f.Min[worst]-bm >= 1 {
			v.Lead += template.HTML(fmt.Sprintf(", %s less than at %s", fmtMin(f.Min[worst]-bm), worst))
		}
		if e, ok := f.Earlier(); ok {
			v.Facts = append(v.Facts, tripFact{"Earlier?", template.HTML(fmt.Sprintf("Leave <b>%s</b>, about %s", e, fmtMin(f.Min[e])))})
		}
		if from, to, ok := f.Avoid(); ok {
			v.Facts = append(v.Facts, tripFact{"Avoid", template.HTML(fmt.Sprintf("<b>%s–%s</b>, up to %s", from, to, fmtMin(f.Min[f.Worst()])))})
		}
		if acc := a.Accuracy(); acc != nil {
			v.Facts = append(v.Facts, tripFact{"Live on the day", template.HTML(fmt.Sprintf("At %s: %s, the forecast said %s", acc.Slot, fmtMin(acc.Live), fmtMin(acc.Forecast)))})
		}
		v.Facts = append(v.Facts, tripFact{"Requests so far", template.HTML(fmt.Sprintf("%d of about %d", v.CallsUsed, v.CallsPlan))})
		v.Changed = a.Changed()
		v.Chart = tripChart(t, a)
		v.Legend = []legendItem{{"Forecast", "c1"}}
		if len(a.Live) > 0 || t.Day == now.Format("2006-01-02") {
			v.Legend = append(v.Legend, legendItem{"Live, on the day", "c2"})
		}
		v.Legend = append(v.Legend, legendItem{"Best start", "tl-best"})
		if _, ok := f.Earlier(); ok {
			v.Legend = append(v.Legend, legendItem{"Earlier option", "tl-alt"})
		}
		v.Moved = a.Moved()
		if v.Moved {
			v.Legend = append(v.Legend, legendItem{"Range over the checks", "tl-range"})
		}
	} else {
		v.Waiting = !v.Past
	}
	for _, ch := range collector.PlanTrip(cfg, t) {
		row := tripCheckRow{}
		switch ch.Kind {
		case "forecast":
			row.Done = !t.LastCheck.IsZero() && !t.LastCheck.Before(ch.At)
			row.When = checkWhen(ch.At, now)
			if ch.At.Equal(t.Created.In(cfg.Location)) {
				row.When = "When planned, " + t.Created.In(cfg.Location).Format("Mon 2 Jan 15:04")
			}
			row.What = fmt.Sprintf("%s · about %d requests", ch.Label, ch.Calls)
		case "live":
			row.Done = !ch.End.After(now)
			row.When = ch.At.Format("Mon ") + ch.At.Format("15:04") + "–" + ch.End.Format("15:04")
			row.What = fmt.Sprintf("%s · up to %d requests", ch.Label, ch.Calls)
		}
		v.Checks = append(v.Checks, row)
	}
	v.State = tripState(t, xs)
	switch {
	case v.Past:
	case v.Progress.Phase != "":
		v.Poll = 2 // a forecast is starting or running: show its progress
	case v.Waiting || t.Day == now.Format("2006-01-02"):
		v.Poll = 10 // the first forecast lands within a minute; live checks come at the trip's interval
	default:
		v.Poll = 60
	}
	render(w, tripPage, http.StatusOK, v)
}

// tripProgress is how far a trip's forecast has come, for the progress card.
type tripProgress struct {
	Phase    string `json:"phase"`              // "" (nothing running) | starting | running
	Done     int    `json:"done"`               // starts answered (or failed) so far
	Total    int    `json:"total"`              // about how many it asks for
	Provider string `json:"provider,omitempty"` // who it asks
	Pct      int    `json:"pct"`
}

// tripProgressOf finds a forecast of t that is running (answers newer than its last finished check)
// or due to start (planned and not run yet, with requests free).
func tripProgressOf(cfg *config.Config, t store.Trip, xs []store.TripSample, now time.Time) tripProgress {
	var at time.Time
	var p tripProgress
	for _, x := range xs {
		if x.Kind == "predicted" && x.CheckAt.After(t.LastCheck) {
			if x.CheckAt.After(at) {
				at, p.Done = x.CheckAt, 0
			}
			if x.CheckAt.Equal(at) {
				p.Done++
				p.Provider = providerName(x.Provider)
			}
		}
	}
	switch {
	case !at.IsZero():
		p.Phase = "running"
		p.Total = max(p.Done, collector.ForecastSize(cfg, t, at))
	case t.Note == "":
		if _, due := collector.DueForecast(cfg, t, now); due {
			p.Phase = "starting"
			p.Total = collector.ForecastSize(cfg, t, now)
		}
	}
	if p.Total > 0 {
		p.Pct = min(100, p.Done*100/p.Total)
	}
	return p
}

// settled leaves out the answers of a forecast that is still running.
func settled(xs []store.TripSample, t store.Trip) []store.TripSample {
	var out []store.TripSample
	for _, x := range xs {
		if x.Kind == "predicted" && x.CheckAt.After(t.LastCheck) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// tripState sums up what a trip's page shows: its answers and its last check. It changes when a
// check has run, so an open trip page knows to reload.
func tripState(t store.Trip, xs []store.TripSample) string {
	return fmt.Sprintf("%d-%d-%x", len(xs), t.LastCheck.Unix(), sha256.Sum256([]byte(t.Note)))
}

// tripStateGet answers an open trip page asking whether there is news.
func (s *Server) tripStateGet(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := s.Store.TripOf(r.Context(), uid(r), id)
	if errors.Is(err, store.ErrNoTrip) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	xs, err := s.Store.TripSamples(r.Context(), t.ID)
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	cfg := s.Live.Get()
	out := struct {
		State string `json:"state"`
		tripProgress
		Chart template.HTML `json:"chart,omitempty"` // the chart with the running forecast drawn in so far
	}{State: tripState(t, xs), tripProgress: tripProgressOf(cfg, t, xs, s.now().In(cfg.Location))}
	if out.Phase == "running" {
		if a := analyse(xs); a.Latest != nil {
			out.Chart = tripChart(t, a)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func relDay(d, now time.Time) string {
	switch n := daysAhead(d, now); {
	case n == 0:
		return "today"
	case n == 1:
		return "tomorrow"
	case n > 1:
		return fmt.Sprintf("in %d days", n)
	case n == -1:
		return "yesterday"
	default:
		return fmt.Sprintf("%d days ago", -n)
	}
}

func checkAsked(at, now time.Time) string {
	switch daysAhead(at, now) {
	case 0:
		return "asked today " + at.Format("15:04")
	case -1:
		return "asked yesterday " + at.Format("15:04")
	}
	return "asked " + at.Format("Mon 2 Jan 15:04")
}

// ---- reading the answers ----

// forecast is one check's answers: minutes per start.
type forecast struct {
	At       time.Time
	Provider string
	Min      map[slots.Clock]float64
}

// Starts are the starts answered, in time order.
func (f *forecast) Starts() []slots.Clock {
	out := make([]slots.Clock, 0, len(f.Min))
	for s := range f.Min {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Best is the quickest start, the earliest of equals.
func (f *forecast) Best() slots.Clock {
	ss := f.Starts()
	best := ss[0]
	for _, s := range ss {
		if f.Min[s] < f.Min[best] {
			best = s
		}
	}
	return best
}

// Worst is the slowest start.
func (f *forecast) Worst() slots.Clock {
	ss := f.Starts()
	worst := ss[0]
	for _, s := range ss {
		if f.Min[s] > f.Min[worst] {
			worst = s
		}
	}
	return worst
}

// Earlier is the earliest start at least an hour before the best that is about as quick: within
// 3 minutes or 5 %.
func (f *forecast) Earlier() (slots.Clock, bool) {
	best := f.Best()
	bm := f.Min[best]
	for _, s := range f.Starts() {
		if s <= best-60 && f.Min[s] <= bm+math.Max(3, bm*0.05) {
			return s, true
		}
	}
	return 0, false
}

// Avoid is the run of starts around the slowest that take more than halfway from the best to the
// worst; only when the worst is at least 10 minutes slower.
func (f *forecast) Avoid() (slots.Clock, slots.Clock, bool) {
	best, worst := f.Best(), f.Worst()
	if f.Min[worst]-f.Min[best] < 10 {
		return 0, 0, false
	}
	limit := f.Min[best] + (f.Min[worst]-f.Min[best])/2
	ss := f.Starts()
	i := sort.Search(len(ss), func(i int) bool { return ss[i] >= worst })
	from, to := i, i
	for from > 0 && f.Min[ss[from-1]] >= limit {
		from--
	}
	for to < len(ss)-1 && f.Min[ss[to+1]] >= limit {
		to++
	}
	return ss[from], ss[to], true
}

// accuracy compares the live drive time at the best start with what the last forecast said.
type accuracy struct {
	Slot           slots.Clock
	Live, Forecast float64
}

func (a accuracy) Off() float64 { return math.Abs(a.Live - a.Forecast) }

// Badge is the list's short verdict: "3 min over the forecast", "on the forecast".
func (a accuracy) Badge() string {
	d := a.Live - a.Forecast
	switch {
	case math.Abs(d) < 1:
		return "On the forecast"
	case d > 0:
		return fmtMin(d) + " over the forecast"
	}
	return fmtMin(-d) + " under the forecast"
}

// answers is everything a trip has learned so far.
type answers struct {
	Checks []*forecast // forecasts with at least one answer, oldest first
	Latest *forecast
	Live   map[slots.Clock]float64
}

func analyse(xs []store.TripSample) answers {
	a := answers{Live: map[slots.Clock]float64{}}
	byAt := map[time.Time]*forecast{}
	for _, x := range xs {
		if x.DurationS <= 0 {
			continue
		}
		m := float64(x.DurationS) / 60
		if x.Kind == "observed" {
			a.Live[x.Slot] = m
			continue
		}
		f := byAt[x.CheckAt]
		if f == nil {
			f = &forecast{At: x.CheckAt, Provider: x.Provider, Min: map[slots.Clock]float64{}}
			byAt[x.CheckAt] = f
			a.Checks = append(a.Checks, f)
		}
		f.Min[x.Slot] = m
	}
	sort.SliceStable(a.Checks, func(i, j int) bool { return a.Checks[i].At.Before(a.Checks[j].At) })
	if n := len(a.Checks); n > 0 {
		a.Latest = a.Checks[n-1]
	}
	return a
}

// Changed says how the best start moved since the check before, when by 15 minutes or more.
func (a answers) Changed() string {
	n := len(a.Checks)
	if n < 2 {
		return ""
	}
	last := a.Checks[n-1]
	was, is := a.Checks[n-2].Best(), last.Best()
	d := int(is) - int(was)
	if d > -15 && d < 15 {
		return ""
	}
	// on a flat curve the pick wanders by noise: only a move that costs something counts
	if m, ok := last.Min[was]; ok && m-last.Min[is] < 2 {
		return ""
	}
	return fmt.Sprintf("The best start moved from %s to %s since the check before.", was, is)
}

// Moved reports whether more than one check answered a start, so the chart has ranges to show.
func (a answers) Moved() bool { return len(a.Checks) > 1 }

// Accuracy pairs the latest forecast's best start with the live answer closest to it (within 15
// minutes), nil while there is none.
func (a answers) Accuracy() *accuracy {
	if a.Latest == nil || len(a.Live) == 0 {
		return nil
	}
	best := a.Latest.Best()
	var pick slots.Clock
	found := false
	for s := range a.Live {
		d := int(s) - int(best)
		if d < 0 {
			d = -d
		}
		if d <= 15 && (!found || d < int(math.Abs(float64(int(pick)-int(best))))) {
			pick, found = s, true
		}
	}
	if !found {
		return nil
	}
	fm := a.Latest.Min[best]
	if v, ok := a.Latest.Min[pick]; ok {
		fm = v
	}
	return &accuracy{Slot: pick, Live: a.Live[pick], Forecast: fm}
}

// tripChart draws the latest forecast as bars by start, on a time axis across the window: the best
// start, an earlier option and the slow run stand out; thin lines show how far the checks ranged;
// a second line, in the report's second colour, is the live answers on the day.
func tripChart(t store.Trip, a answers) template.HTML {
	f := a.Latest
	// x: every 5 minutes across the window, so starts of any interval and the refined ones sit at
	// their true time; the line bridges the gaps between the starts asked for
	const grid = 5
	var xs []string
	for c := t.Window.From; c <= t.Window.To; c += grid {
		xs = append(xs, c.String())
	}
	fc := Series{Name: "Forecast", Class: "c1", Values: map[string]float64{}}
	for s, v := range f.Min {
		fc.Values[s.String()] = v
	}
	ex := chartExtras{Gap: int(t.Every()/time.Minute)/grid + 1, Marks: map[string]string{}, At: map[string]chartAt{}, BaseTips: map[string]string{}}
	if from, to, ok := f.Avoid(); ok {
		ex.Band = &chartBand{From: from.String(), To: to.String(), Label: "slow"}
	}
	best := f.Best()
	early, hasEarly := f.Earlier()
	for _, s := range f.Starts() {
		cls := ""
		switch {
		case s == best:
			cls = "tl-best"
		case hasEarly && s == early:
			cls = "tl-alt"
		}
		if cls != "" {
			ex.Marks[s.String()], ex.BaseTips[s.String()] = cls, cls
		}
	}
	span := func(s slots.Clock) (float64, float64) {
		l, h := math.Inf(1), math.Inf(-1)
		for _, c := range a.Checks {
			if v, ok := c.Min[s]; ok {
				l, h = math.Min(l, v), math.Max(h, v)
			}
		}
		return l, h
	}
	for _, s := range f.Starts() {
		if l, h := span(s); h-l >= 1 {
			ex.Values = append(ex.Values, l, h)
			ex.At[s.String()] = chartAt{Rows: [][3]string{{"tl-range", "Checks ranged", fmtMin(l) + "–" + fmtMin(h)}},
				Draw: func(x float64, y func(float64) float64) string {
					return fmt.Sprintf(`<line class="tl-range" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, x, x, y(h), y(l))
				}}
		}
	}
	series := []Series{fc}
	if len(a.Live) > 0 {
		live := Series{Name: "Live", Class: "c2", Values: map[string]float64{}}
		for s, lv := range a.Live {
			if t.Window.Contains(s) {
				live.Values[s.String()] = lv
			}
		}
		series = append(series, live)
	}
	return lineChart(SizeWide, t.Name+": drive time by start", xs, series, ex)
}
