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
	if code != 200 || !strings.Contains(body, "Plan a trip") || !strings.Contains(body, `data-from="06:00" data-to="08:00">To work</option>`) ||
		!strings.Contains(body, "No trip coming up") {
		t.Fatalf("trips page: %d\n%s", code, body)
	}

	loc := live.Get().Location
	tomorrow := time.Now().In(loc).AddDate(0, 0, 1).Format("2006-01-02")
	bad := url.Values{"commute": {"1"}, "day": {"2020-01-01"}, "from": {"21:00"}, "to": {"12:00"}}
	code, body = do(t, c, srv, "POST", "/trips", bad)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Pick today or a day ahead.") || !strings.Contains(body, "Give a start and a later end") {
		t.Fatalf("bad trip: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/trips", url.Values{"commute": {"1"}, "day": {tomorrow}, "from": {"05:00"}, "to": {"19:00"}}); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "12 hours or less") {
		t.Fatalf("long window: %d", code)
	}
	good := url.Values{"commute": {"1"}, "day": {tomorrow}, "from": {"12:00"}, "to": {"21:00"}}
	code, where := do(t, c, srv, "POST", "/trips", good)
	if code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("plan: %d %s", code, where)
	}
	tr, err := st.TripOf(ctx, 1, 1)
	if err != nil || tr.Day != tomorrow || tr.Window.String() != "12:00-21:00" || tr.Name != "To work" || tr.Origin != "52.500000,13.400000" {
		t.Fatalf("stored %+v %v", tr, err)
	}
	if code, body := do(t, c, srv, "GET", "/trips/1", nil); code != 200 || !strings.Contains(body, "First forecast on its way") || !strings.Contains(body, `<base href="../">`) {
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
	if err := st.InsertTripSample(ctx, store.TripSample{TripID: 1, CheckAt: time.Now(), Kind: "predicted", Provider: "tomtom",
		Slot: tr.Window.From, DurationS: 3600}); err != nil {
		t.Fatal(err)
	}
	if state() == before {
		t.Fatal("state unchanged after an answer")
	}
	if code, body := do(t, c, srv, "GET", "/trips/1", nil); code != 200 || !strings.Contains(body, `class="line tl-line"`) || strings.Contains(body, "tl-bar") {
		t.Fatalf("trip chart is not a line: %d", code)
	}

	// someone else's trip: not shown, not deleted
	w, _ := slots.ParseWindow("12:00-21:00")
	other, err := st.CreateTrip(ctx, store.Trip{UserID: 99, Name: "Theirs", Origin: "a", Destination: "b", Day: tomorrow, Window: w, Created: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	path := "/trips/" + strconv.FormatInt(other, 10)
	if code, _ := do(t, c, srv, "GET", path, nil); code != http.StatusNotFound {
		t.Fatalf("other's trip: %d", code)
	}
	if code, _ := do(t, c, srv, "POST", path+"/delete", url.Values{}); code != http.StatusNotFound {
		t.Fatalf("delete other's trip: %d", code)
	}
	if _, err := st.TripOf(ctx, 99, other); err != nil {
		t.Fatalf("other's trip gone: %v", err)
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

	if code, where := do(t, c, srv, "POST", "/trips/1/delete", url.Values{}); code != http.StatusSeeOther || where != "/trips" {
		t.Fatalf("delete: %d %s", code, where)
	}
	if _, err := st.TripOf(ctx, 1, 1); err != store.ErrNoTrip {
		t.Fatalf("deleted trip still there: %v", err)
	}
}

// A trip between two places typed in the form, with no commute needed.
func TestTripAnyPlaces(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	code, body := do(t, c, srv, "GET", "/trips", nil)
	if code != 200 || !strings.Contains(body, `name="commute" value="0"`) || !strings.Contains(body, `id="origin_q"`) ||
		strings.Contains(body, `id="tp-places" hidden`) || strings.Contains(body, "Add a commute first") {
		t.Fatalf("trips page without commutes: %d\n%s", code, body)
	}

	tomorrow := time.Now().In(live.Get().Location).AddDate(0, 0, 1).Format("2006-01-02")
	form := func(origin, dest, name string) url.Values {
		return url.Values{"commute": {"0"}, "day": {tomorrow}, "from": {"14:00"}, "to": {"18:00"},
			"origin_q": {origin}, "dest_q": {dest}, "name": {name}}
	}
	code, body = do(t, c, srv, "POST", "/trips", form("Hamburg Hbf", "", ""))
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter an address or pick a suggestion.") ||
		!strings.Contains(body, `value="Resolved Hamburg Hbf"`) {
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

	// a picked suggestion keeps its spot; anything typed is looked up
	picked := form("Hamburg Hbf", "Kiel", "")
	picked.Set("origin_coords", "53.552700,10.006700")
	picked.Set("origin_label", "Hamburg Hbf")
	code, where := do(t, c, srv, "POST", "/trips", picked)
	if code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("plan: %d %s", code, where)
	}
	tr, err := st.TripOf(ctx, 1, 1)
	if err != nil || tr.CommuteID != 0 || tr.Origin != "53.552700,10.006700" || tr.OriginLabel != "Hamburg Hbf" ||
		tr.Destination != "52.400000,13.400000" || tr.DestinationLabel != "Resolved Kiel" || tr.Name != "Hamburg Hbf → Resolved Kiel" ||
		tr.Window.String() != "14:00-18:00" {
		t.Fatalf("stored %+v %v", tr, err)
	}
	if code, where := do(t, c, srv, "POST", "/trips", form("53.55,10.0", "Kiel", "Sunday drive")); code != http.StatusSeeOther || where != "/trips/2" {
		t.Fatalf("named: %d %s", code, where)
	}
	if tr, _ := st.TripOf(ctx, 1, 2); tr.Name != "Sunday drive" {
		t.Fatalf("name %q", tr.Name)
	}

	// with a commute, the form still offers it, and other places come first
	if code, _ := do(t, c, srv, "POST", "/commute", commuteValues()); code != http.StatusSeeOther {
		t.Fatalf("commute: %d", code)
	}
	code, body = do(t, c, srv, "GET", "/trips", nil)
	if code != 200 || !strings.Contains(body, `<option value="0" selected>Other places…</option>`) || !strings.Contains(body, `>To work</option>`) {
		t.Fatalf("trips page with a commute: %d\n%s", code, body)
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
