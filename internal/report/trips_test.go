package report

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// tripForm is a trip from the commute's start (picked) to its destination (typed).
func tripForm(day string) url.Values {
	return url.Values{"origin_q": {"Picked Home"}, "origin_label": {"Picked Home"}, "origin_coords": {"52.500000,13.400000"},
		"dest_q": {"Some Street 2, Town"}, "day": {day}, "from": {"12:00"}, "to": {"21:00"}, "every": {"30"}}
}

func TestTripFlow(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	if code, _ := do(t, c, srv, "POST", "/commute", commuteValues()); code != http.StatusSeeOther {
		t.Fatalf("commute: %d", code)
	}
	if code, _ := do(t, client(t), srv, "GET", "/trips", nil); code != http.StatusSeeOther {
		t.Fatalf("anonymous trips page: %d", code)
	}
	code, body := do(t, c, srv, "GET", "/trips", nil)
	if code != 200 || !strings.Contains(body, "Plan a trip") || strings.Contains(body, `name="commute"`) || !strings.Contains(body, `id="origin_q"`) ||
		!strings.Contains(body, "No trip coming up") || !strings.Contains(body, `"label":"Picked Home"`) {
		t.Fatalf("trips page: %d\n%s", code, body)
	}

	loc := live.Get().Location
	tomorrow := time.Now().In(loc).AddDate(0, 0, 1).Format("2006-01-02")
	bad := tripForm("2020-01-01")
	bad.Set("from", "21:00")
	bad.Set("to", "12:00")
	bad.Set("every", "7")
	code, body = do(t, c, srv, "POST", "/trips", bad)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Pick today or a day ahead.") || !strings.Contains(body, "Give a start and a later end") ||
		!strings.Contains(body, "Pick how often to check.") {
		t.Fatalf("bad trip: %d", code)
	}
	long := tripForm(tomorrow)
	long.Set("from", "05:00")
	long.Set("to", "19:00")
	if code, body := do(t, c, srv, "POST", "/trips", long); code != http.StatusUnprocessableEntity || !strings.Contains(body, "12 hours or less") {
		t.Fatalf("long window: %d", code)
	}
	good := tripForm(tomorrow)
	code, where := do(t, c, srv, "POST", "/trips", good)
	if code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("plan: %d %s", code, where)
	}
	tr, err := st.TripOf(ctx, 1, 1)
	if err != nil || tr.Day != tomorrow || tr.Window.String() != "12:00-21:00" || tr.Name != "Picked Home → Resolved Some Street 2" ||
		tr.Origin != "52.500000,13.400000" || tr.CommuteID != 1 || tr.Every() != 30*time.Minute {
		t.Fatalf("stored %+v %v", tr, err)
	}
	if code, body := do(t, c, srv, "GET", "/trips/1", nil); code != 200 || !strings.Contains(body, "Starting the forecast") || !strings.Contains(body, `<base href="../">`) ||
		!strings.Contains(body, `href="trips/1/edit"`) {
		t.Fatalf("trip page: %d\n%s", code, body)
	}

	// an open trip page asks for news and reloads when a check has run
	if _, body := do(t, c, srv, "GET", "/trips/1", nil); !strings.Contains(body, "trips/1/state") || strings.Contains(body, "reload the page") {
		t.Fatalf("trip page polls: %s", body)
	}
	state := func() string {
		code, body := do(t, c, srv, "GET", "/trips/1/state", nil)
		if code != 200 || !strings.Contains(body, `"state":`) {
			t.Fatalf("state: %d %s", code, body)
		}
		return body
	}
	before := state()
	if !strings.Contains(before, `"phase":"starting"`) {
		t.Fatalf("not starting: %s", before)
	}
	// a forecast running: progress, and the chart drawn in so far
	checkAt := time.Now().Truncate(time.Second)
	if err := st.InsertTripSample(ctx, store.TripSample{TripID: 1, CheckAt: checkAt, Kind: "predicted", Provider: "tomtom",
		Slot: tr.Window.From, DurationS: 3600}); err != nil {
		t.Fatal(err)
	}
	running := state()
	if running == before || !strings.Contains(running, `"phase":"running","done":1,"total":`) || !strings.Contains(running, `"provider":"TomTom"`) ||
		!strings.Contains(running, `"chart":"\u003csvg class=\"chart\"`) {
		t.Fatalf("running: %s", running)
	}
	if _, body := do(t, c, srv, "GET", "/trips/1", nil); !strings.Contains(body, "Checking start times · 1 of") || strings.Contains(body, `id="tp-prog" aria-live="polite" hidden`) {
		t.Fatalf("progress card: %s", body)
	}
	// done: no progress, the chart looks like the commute charts
	if err := st.SetTripCheck(ctx, 1, checkAt, ""); err != nil {
		t.Fatal(err)
	}
	if done := state(); strings.Contains(done, `"phase":"running"`) || strings.Contains(done, `"chart"`) {
		t.Fatalf("done: %s", done)
	}
	if code, body := do(t, c, srv, "GET", "/trips/1", nil); code != 200 || !strings.Contains(body, `<svg class="chart" viewBox="0 0 900 190"`) ||
		!strings.Contains(body, `class="line c1"`) || !strings.Contains(body, `class="mark tl-best"`) || strings.Contains(body, "tchart") {
		t.Fatalf("trip chart: %d\n%s", code, body)
	}

	// someone else's trip: not shown, not changed, not deleted
	w, _ := slots.ParseWindow("12:00-21:00")
	other, err := st.CreateTrip(ctx, store.Trip{UserID: 99, Name: "Theirs", Origin: "a", Destination: "b", Day: tomorrow, Window: w, Created: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	path := "/trips/" + strconv.FormatInt(other, 10)
	for _, req := range []struct{ method, path string }{{"GET", path}, {"GET", path + "/edit"}, {"GET", path + "/state"}, {"POST", path}, {"POST", path + "/delete"}} {
		if code, _ := do(t, c, srv, req.method, req.path, good); code != http.StatusNotFound {
			t.Fatalf("other's trip %s %s: %d", req.method, req.path, code)
		}
	}
	if x, err := st.TripOf(ctx, 99, other); err != nil || x.Name != "Theirs" {
		t.Fatalf("other's trip touched: %+v %v", x, err)
	}

	// at most five coming up
	for range 4 {
		if code, _ := do(t, c, srv, "POST", "/trips", good); code != http.StatusSeeOther {
			t.Fatalf("plan more: %d", code)
		}
	}
	if code, body := do(t, c, srv, "POST", "/trips", good); code != http.StatusUnprocessableEntity || !strings.Contains(body, "the most at a time") {
		t.Fatalf("sixth trip: %d", code)
	}
	// editing one of five is fine
	if code, _ := do(t, c, srv, "POST", "/trips/3", good); code != http.StatusSeeOther {
		t.Fatalf("edit at the limit: %d", code)
	}

	if code, where := do(t, c, srv, "POST", "/trips/1/delete", url.Values{}); code != http.StatusSeeOther || !strings.HasPrefix(where, "/trips?deleted=") {
		t.Fatalf("delete: %d %s", code, where)
	}
	if _, err := st.TripOf(ctx, 1, 1); err != store.ErrNoTrip {
		t.Fatalf("deleted trip still there: %v", err)
	}
}

// The form's places: errors, a name, and the same place twice.
func TestTripPlaces(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	tomorrow := time.Now().In(live.Get().Location).AddDate(0, 0, 1).Format("2006-01-02")
	form := func(origin, dest, name string) url.Values {
		return url.Values{"day": {tomorrow}, "from": {"14:00"}, "to": {"18:00"}, "every": {"5"},
			"origin_q": {origin}, "dest_q": {dest}, "name": {name}}
	}
	code, body := do(t, c, srv, "POST", "/trips", form("Hamburg Hbf", "", ""))
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter an address or pick a suggestion.") ||
		!strings.Contains(body, `value="Resolved Hamburg Hbf"`) || !strings.Contains(body, `value="5" checked`) {
		t.Fatalf("no destination: %d\n%s", code, body)
	}
	if code, body := do(t, c, srv, "POST", "/trips", form("Nowhere at all", "Kiel", "")); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "no place found") {
		t.Fatalf("unknown place: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/trips", form("53.55,10.0", "53.55,10.0", "")); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Start and destination are the same place.") {
		t.Fatalf("same place: %d", code)
	}
	if code, where := do(t, c, srv, "POST", "/trips", form("53.55,10.0", "Kiel", "Sunday drive")); code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("named: %d %s", code, where)
	}
	if tr, _ := st.TripOf(ctx, 1, 1); tr.Name != "Sunday drive" || tr.CommuteID != 0 || tr.Every() != 5*time.Minute {
		t.Fatalf("stored %+v", tr)
	}
}

// Editing a trip: a new name keeps what it learned, anything else starts it over.
func TestTripEdit(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	tomorrow := time.Now().In(live.Get().Location).AddDate(0, 0, 1).Format("2006-01-02")
	f := tripForm(tomorrow)
	if code, _ := do(t, c, srv, "POST", "/trips", f); code != http.StatusSeeOther {
		t.Fatalf("plan: %d", code)
	}
	tr, _ := st.TripOf(ctx, 1, 1)
	if err := st.InsertTripSample(ctx, store.TripSample{TripID: 1, CheckAt: time.Now(), Kind: "predicted", Provider: "tomtom", Slot: tr.Window.From, DurationS: 3600}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTripCheck(ctx, 1, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	code, body := do(t, c, srv, "GET", "/trips/1/edit", nil)
	if code != 200 || !strings.Contains(body, `<base href="../../">`) || !strings.Contains(body, `action="trips/1"`) || !strings.Contains(body, `value="Picked Home"`) ||
		!strings.Contains(body, `value="12:00"`) || strings.Contains(body, "Coming up") {
		t.Fatalf("edit page: %d\n%s", code, body)
	}
	f.Set("name", "Renamed")
	f.Set("dest_q", "Resolved Some Street 2, Town")
	f.Set("dest_label", "Resolved Some Street 2, Town")
	f.Set("dest_coords", "52.400000,13.400000")
	if code, where := do(t, c, srv, "POST", "/trips/1", f); code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("rename: %d %s", code, where)
	}
	xs, _ := st.TripSamples(ctx, 1)
	if tr, _ := st.TripOf(ctx, 1, 1); tr.Name != "Renamed" || len(xs) != 1 || tr.LastCheck.IsZero() {
		t.Fatalf("rename dropped answers: %+v %d", tr, len(xs))
	}
	f.Set("every", "10")
	f.Set("from", "14:00")
	if code, _ := do(t, c, srv, "POST", "/trips/1", f); code != http.StatusSeeOther {
		t.Fatalf("change: %d", code)
	}
	xs, _ = st.TripSamples(ctx, 1)
	if tr, _ := st.TripOf(ctx, 1, 1); tr.Window.String() != "14:00-21:00" || tr.Every() != 10*time.Minute || len(xs) != 0 || !tr.LastCheck.IsZero() {
		t.Fatalf("change kept old answers: %+v %d", tr, len(xs))
	}
	f.Set("day", "2020-01-01")
	if code, body := do(t, c, srv, "POST", "/trips/1", f); code != http.StatusUnprocessableEntity || !strings.Contains(body, `action="trips/1"`) {
		t.Fatalf("bad edit: %d", code)
	}
}

// Favourite places: saved from the trip form, offered in its address boxes, removed again.
func TestFavouritePlaces(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/places", url.Values{"name": {"Home"}, "coords": {""}}); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Pick the place from the suggestions first.") {
		t.Fatalf("no place: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/places", url.Values{"name": {"Home"}, "coords": {"53.550000,10.000000"}, "label": {"Main St 1, Hamburg"}}); code != http.StatusOK || !strings.Contains(body, `"name":"Home"`) {
		t.Fatalf("save: %d %s", code, body)
	}
	if code, body := do(t, c, srv, "POST", "/places", url.Values{"name": {"home"}, "coords": {"53.6,10.1"}}); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "called Home already") {
		t.Fatalf("same name: %d", code)
	}
	code, body := do(t, c, srv, "GET", "/trips", nil)
	if code != 200 || !strings.Contains(body, `"name":"Home","label":"Main St 1, Hamburg","lat":53.55,"lon":10`) || strings.Contains(body, "Favourite places") {
		t.Fatalf("trips page: %d\n%s", code, body)
	}
	if code, body := do(t, c, srv, "GET", "/profile", nil); code != 200 || !strings.Contains(body, `action="places/1/delete"`) || !strings.Contains(body, "Main St 1, Hamburg") {
		t.Fatalf("profile: %d", code)
	}
	if code, _ := do(t, c, srv, "POST", "/places/2/delete", url.Values{}); code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", code)
	}
	if code, where := do(t, c, srv, "POST", "/places/1/delete", url.Values{}); code != http.StatusSeeOther || !strings.HasPrefix(where, "/profile?done=") {
		t.Fatalf("delete: %d %s", code, where)
	}
	if ps, _ := st.PlacesOf(ctx, 1); len(ps) != 0 {
		t.Fatalf("left: %+v", ps)
	}
}

func TestTripAnswers(t *testing.T) {
	at1 := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)
	at2 := at1.Add(48 * time.Hour)
	var xs []store.TripSample
	add := func(at time.Time, kind, clock string, min int) {
		c, _ := slots.ParseClock(clock)
		xs = append(xs, store.TripSample{CheckAt: at, Kind: kind, Slot: c, DurationS: min * 60})
	}
	// first check: quickest at 12:00; second: quickest at 19:30, 12:00 now 2 min slower
	for _, p := range []struct {
		c    string
		a, b int
	}{{"12:00", 50, 51}, {"13:00", 52, 56}, {"15:00", 80, 82}, {"16:00", 90, 92}, {"17:00", 78, 80}, {"19:30", 51, 49}, {"21:00", 53, 52}} {
		add(at1, "predicted", p.c, p.a)
		add(at2, "predicted", p.c, p.b)
	}
	add(at2, "observed", "19:30", 53)
	a := analyse(xs)
	f := a.Latest
	if len(a.Checks) != 2 || f.Best().String() != "19:30" || f.Worst().String() != "16:00" {
		t.Fatalf("checks %d best %s worst %s", len(a.Checks), f.Best(), f.Worst())
	}
	if from, to, ok := f.Avoid(); !ok || from.String() != "15:00" || to.String() != "17:00" {
		t.Fatalf("avoid %s–%s %v", from, to, ok)
	}
	if e, ok := f.Earlier(); !ok || e.String() != "12:00" {
		t.Fatalf("earlier %s %v", e, ok)
	}
	if got := a.Changed(); got != "The best start moved from 12:00 to 19:30 since the check before." {
		t.Fatalf("changed %q", got)
	}
	if acc := a.Accuracy(); acc == nil || acc.Badge() != "4\u00a0min over the forecast" {
		t.Fatalf("accuracy %+v", acc)
	}
}

func TestTripHolidays(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	nw, ni, nl := "51.450,7.010", "51.534,9.934", "52.370,4.895"
	for _, c := range []struct {
		name, origin, dest, day, want string
	}{
		{"nothing picked: nationwide", "", "", "2026-12-25", "Christmas Day"},
		{"nothing picked: not one of a few states", "", "", "2027-01-06", ""},
		{"only an end abroad picked: nationwide", nl, "", "2027-01-01", "New Year's Day"},
		{"both ends abroad", nl, nl, "2026-12-25", ""},
		{"a state without Epiphany", nw, ni, "2027-01-06", ""},
		{"an end with Epiphany", nw, "48.137,11.575", "2027-01-06", "Epiphany"},
	} {
		if got := tripHolidays(c.origin, c.dest, now)[c.day]; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	srv, _, _ := settingsServer(t)
	c := client(t)
	if code, _ := do(t, c, srv, "GET", "/trips/holidays", nil); code == http.StatusOK {
		t.Error("holidays without signing in")
	}
	register(t, c, srv)
	if code, body := do(t, c, srv, "GET", "/trips/holidays?origin="+nw+"&dest=", nil); code != http.StatusOK || !strings.HasPrefix(body, "{") {
		t.Errorf("holidays: %d %s", code, body)
	}
}
