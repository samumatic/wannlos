package report

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

func TestNextDayPastHolidayWeeks(t *testing.T) {
	// Fridays only: 25 Dec and 1 Jan are public holidays, so the next trip is two weeks away
	w, _ := slots.ParseWindow("13:00-15:00")
	cm := store.Commute{Weekdays: []time.Weekday{time.Friday}, Window: w, Origin: "51.614,7.197", Destination: "50.938,6.960"}
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	n := newNext(cm, []Recommendation{{Weekday: time.Friday, Slot: "13:10", Median: 40}}, nil, now)
	if n == nil || n.When != "Fri 8 Jan" || n.Skip != "Fri 25 Dec is Christmas Day" {
		t.Fatalf("%+v", n)
	}
}

func TestLiveNow(t *testing.T) {
	cm := store.Commute{}
	step := 10 * time.Minute
	pt := func(date, slot string, min int) store.Point {
		d, _ := time.Parse("2006-01-02", date)
		return store.Point{LocalDate: date, Weekday: d.Weekday(), Slot: slot, DurationS: min * 60}
	}
	usual := []store.Point{pt("2026-12-03", "07:10", 50), pt("2026-12-10", "07:10", 52), pt("2026-12-17", "07:10", 51), pt("2026-12-16", "07:10", 90)}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 24, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		name  string
		min   int
		now   time.Time
		usual string
		slow  bool
		none  bool
	}{
		{"slow", 60, at(7, 11), "9 min longer than usual", true, false},
		{"a little slow", 53, at(7, 11), "2 min longer than usual", false, false},
		{"quick", 45, at(7, 11), "6 min quicker than usual", false, false},
		{"same", 51, at(7, 19), "as usual", false, false},
		{"too old", 60, at(7, 30), "", false, true},
	} {
		l := newLive(cm, append([]store.Point{pt("2026-12-24", "07:00", 99), pt("2026-12-24", "07:10", c.min)}, usual...), step, c.now)
		if c.none {
			if l != nil {
				t.Errorf("%s: %+v", c.name, l)
			}
			continue
		}
		if l == nil || l.Slot != "07:10" || l.Usual != c.usual || l.Slow != c.slow {
			t.Errorf("%s: %+v", c.name, l)
		}
	}
	if l := newLive(cm, append(usual[:2:2], pt("2026-12-24", "07:10", 60)), step, at(7, 11)); l == nil || l.Usual != "" {
		t.Errorf("few drives: %+v", l)
	}
	if l := newLive(cm, usual, step, at(7, 11)); l != nil {
		t.Errorf("nothing today: %+v", l)
	}
}

func TestSidebarLeaveEndsOncePassed(t *testing.T) {
	w, _ := slots.ParseWindow("06:30-08:30")
	c := store.Commute{ID: 1, Weekdays: []time.Weekday{time.Thursday}, Window: w}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 3, h, m, 0, 0, time.UTC) }
	picks := map[int64]string{1: "07:10"}
	for _, x := range []struct {
		now   time.Time
		picks map[int64]string
		want  string
	}{{at(7, 10), picks, "07:10"}, {at(7, 11), picks, ""}, {at(8, 0), nil, "06:30"}, {at(8, 31), nil, ""}} {
		if got := todayLeave(c, x.now, x.picks); got != x.want {
			t.Errorf("%v %v: %q, want %q", x.now, x.picks, got, x.want)
		}
	}
}

func TestTownOf(t *testing.T) {
	for in, want := range map[string]string{
		"Some Street 5, 34123 Southtown":          "Southtown",
		"Station, Some Square 1, 37073 Bad Town":  "Bad Town",
		"Some Street 5, 34123 Southtown, Germany": "Southtown",
		"Southtown":     "Southtown",
		"Some Street 5": "",
		"1 Main Street, Springfield, IL 62704, USA": "",
		"51.5,9.9": "",
		"":         "",
	} {
		if got := townOf(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCommuteWithoutNameIsNamedAfterTown(t *testing.T) {
	srv, _, st := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	do(t, c, srv, "POST", "/settings", baseForm())
	v := commuteValues()
	v.Set("name", "")
	v.Set("dest_q", "Some Street 2, 34123 Southtown")
	v.Set("dest_label", "Some Street 2, 34123 Southtown")
	v.Set("dest_coords", "52.400000,13.400000")
	if code, loc := do(t, c, srv, "POST", "/commute", v); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	cs, _ := st.Commutes(context.Background())
	if len(cs) != 1 || cs[0].Name != "To Southtown" || placeName(cs[0]) != "Southtown" {
		t.Fatalf("%+v", cs)
	}
}

func TestLoginLeadsBack(t *testing.T) {
	for in, want := range map[string]string{
		"/c/1": "/c/1", "/trips?like=2": "/trips?like=2", "": "", "//evil.example": "", "https://evil.example/": "",
		`/\evil.example`: "", "c/1": "", "/\t/evil.example": "",
	} {
		if got := localPath(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	srv, _, _ := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	do(t, c, srv, "POST", "/settings", baseForm())
	do(t, c, srv, "POST", "/commute", commuteValues())
	other := client(t)
	if _, body := do(t, other, srv, "GET", "/login?next=%2Fc%2F1", nil); !strings.Contains(body, `name="next" value="/c/1"`) {
		t.Fatal("the form doesn't keep the page")
	}
	login := url.Values{"username": {"admin"}, "password": {"correct horse"}, "next": {"/c/1"}}
	if code, loc := do(t, other, srv, "POST", "/login", login); code != http.StatusSeeOther || loc != "/c/1" {
		t.Fatalf("%d %s", code, loc)
	}
	login.Set("next", "//evil.example")
	if _, loc := do(t, client(t), srv, "POST", "/login", login); loc != "/" {
		t.Fatalf("left the app: %s", loc)
	}
}

func TestTripLike(t *testing.T) {
	w, _ := slots.ParseWindow("12:00-21:00")
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC) // a Thursday
	old := store.Trip{Name: "Home", Origin: "51.1,9.1", OriginLabel: "A", Destination: "51.2,9.2", DestinationLabel: "B", Day: "2026-12-20", Window: w, EveryMin: 15}
	f := tripLike(old, false, now)
	if f.Day != "2026-12-27" || f.Name != "Home" || f.From != "12:00" || f.To != "21:00" || f.EveryMin != 15 || f.Origin.Label != "A" || f.Dest.Coords != "51.2,9.2" {
		t.Errorf("again: %+v", f)
	}
	if f := tripLike(old, true, now); f.Day != "2026-12-25" || f.Name != "" || f.Origin.Label != "B" || f.Dest.Label != "A" {
		t.Errorf("way back of a past trip: %+v", f)
	}
	old.Day = "2026-12-26"
	if f := tripLike(old, true, now); f.Day != "2026-12-26" {
		t.Errorf("way back of a coming trip: %+v", f)
	}
	old.Day, old.Name = "2026-12-24", "A → B" // today: again means a week later, and an automatic name is made anew
	if f := tripLike(old, false, now); f.Day != "2026-12-31" || f.Name != "" {
		t.Errorf("again, from today: %+v", f)
	}
}

func TestTodayShowsTripsComingUp(t *testing.T) {
	srv, _, st := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	do(t, c, srv, "POST", "/settings", baseForm())
	do(t, c, srv, "POST", "/commute", commuteValues())
	w, _ := slots.ParseWindow("00:00-23:59")
	for name, days := range map[string]int{"Soon": 1, "Later": 5} {
		if _, err := st.CreateTrip(context.Background(), store.Trip{UserID: 1, Name: name, Origin: "51.1,9.1", Destination: "51.2,9.2",
			Day: time.Now().AddDate(0, 0, days).Format("2006-01-02"), Window: w, Created: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	_, body := do(t, c, srv, "GET", "/c/1", nil) // one route: its report is the first page
	if !strings.Contains(body, "Trips coming up") || !strings.Contains(body, "<b>Soon</b>") || strings.Contains(body, "<b>Later</b>") {
		t.Fatal("the trip of the next days is missing, or a later one shows")
	}
}
