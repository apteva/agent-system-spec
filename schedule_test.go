package agentsystem

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestScheduleNext(t *testing.T) {
	for _, c := range []struct {
		name      string
		s         Schedule
		now, want string
	}{
		{"later today", Schedule{Every: "day", At: "09:00"}, "2026-05-01T08:59:59Z", "2026-05-01T09:00:00Z"},
		{"exactly now is over", Schedule{Every: "day", At: "09:00"}, "2026-05-01T09:00:00Z", "2026-05-02T09:00:00Z"},
		{"local time in summer", Schedule{Every: "week", On: []string{"monday"}, At: "09:00", Timezone: "Europe/Paris"}, "2026-07-01T00:00:00Z", "2026-07-06T07:00:00Z"},
		{"local time in winter", Schedule{Every: "week", On: []string{"monday"}, At: "09:00", Timezone: "Europe/Paris"}, "2026-12-01T00:00:00Z", "2026-12-07T08:00:00Z"},
		{"across the clock change", Schedule{Every: "day", At: "09:00", Timezone: "Europe/Paris"}, "2026-03-28T08:00:00Z", "2026-03-29T07:00:00Z"},
		{"a repeated hour counts once", Schedule{Every: "day", At: "02:30", Timezone: "Europe/Paris"}, "2026-10-25T01:30:00Z", "2026-10-26T01:30:00Z"},
		{"local date differs", Schedule{Every: "day", At: "00:30", Timezone: "Asia/Tokyo"}, "2026-05-01T15:00:00Z", "2026-05-01T15:30:00Z"},
		{"several weekdays", Schedule{Every: "week", On: []string{"friday", "tuesday"}, At: "10:00"}, "2026-05-01T10:00:00Z", "2026-05-05T10:00:00Z"},
		{"last day of a short month", Schedule{Every: "month", Day: 31, At: "18:00"}, "2026-02-01T00:00:00Z", "2026-02-28T18:00:00Z"},
		{"next month", Schedule{Every: "month", Day: 1, At: "08:00"}, "2026-12-01T08:00:00Z", "2027-01-01T08:00:00Z"},
		{"hour", Schedule{Every: "hour", At: "00:15"}, "2026-05-01T09:15:00Z", "2026-05-01T10:15:00Z"},
		{"hour with a half hour zone", Schedule{Every: "hour", At: "00:00", Timezone: "Asia/Kolkata"}, "2026-05-01T09:10:05.5Z", "2026-05-01T09:30:00Z"},
	} {
		now, err := time.Parse(time.RFC3339Nano, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.s.Validate(); err != nil {
			t.Error(c.name, err)
		}
		if got := c.s.Next(now).Format(time.RFC3339); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
