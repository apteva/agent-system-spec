package openclaw

import (
	"slices"
	"testing"

	spec "github.com/apteva/agent-system-spec"
)

func TestCron(t *testing.T) {
	for _, c := range []struct {
		s    spec.Schedule
		want []string
		zone string
	}{
		{spec.Schedule{Every: "hour", At: "00:07"}, []string{"7 * * * *"}, "UTC"},
		{spec.Schedule{Every: "day", At: "09:05"}, []string{"5 9 * * *"}, "UTC"},
		{spec.Schedule{Every: "week", On: []string{"sunday", "monday"}, At: "18:30"}, []string{"30 18 * * 1,0"}, "UTC"},
		{spec.Schedule{Every: "month", Day: 28, At: "00:00"}, []string{"0 0 28 * *"}, "UTC"},
		{spec.Schedule{Every: "day", At: "09:05", Timezone: "Europe/Paris"}, []string{"5 9 * * *"}, "Europe/Paris"},
		// No hour comes twice in UTC.
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "Europe/Paris"}, []string{"7 * * * *"}, "UTC"},
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "Asia/Kolkata"}, []string{"37 * * * *"}, "UTC"},
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "America/St_Johns"}, []string{"37 * * * *"}, "UTC"},
		// February has its last day instead.
		{spec.Schedule{Every: "month", Day: 30, At: "08:00"}, []string{"0 8 30 1,3-12 *", "0 8 L 2 *"}, "UTC"},
		{spec.Schedule{Every: "month", Day: 31, At: "08:00"}, []string{"0 8 L * *"}, "UTC"},
	} {
		if err := c.s.Validate(); err != nil {
			t.Fatal(err)
		}
		if got, zone := cron(c.s); !slices.Equal(got, c.want) || zone != c.zone {
			t.Errorf("%v: %v %s instead of %v %s", c.s, got, zone, c.want, c.zone)
		}
	}
}
