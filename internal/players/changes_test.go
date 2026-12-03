package players

import (
	"slices"
	"testing"

	"github.com/Crunging/Ludock/internal/games"
)

// Successive readings can switch sources, fail, arrive late or belong to a new run.
func TestPlayerChangeAlerts(t *testing.T) {
	list := func(at int64, names ...string) Reading {
		return Reading{ContainerID: "game", StartedAt: 1, CheckedAt: at, Via: ViaConsole,
			Players: games.Players{Online: len(names), Names: names, IDs: names}}
	}
	query := func(at int64, count int, names ...string) Reading {
		return Reading{ContainerID: "game", StartedAt: 1, CheckedAt: at, Via: ViaQuery,
			Players: games.Players{Online: count}, queryNames: names}
	}
	failed := list(3)
	failed.Failed = true
	restarted := list(4)
	restarted.StartedAt = 3
	replaced := list(5, "Lee")
	replaced.ContainerID = "replacement"
	renamed := list(3, "New name")
	renamed.IDs = []string{"Alex"}
	for _, tc := range []struct {
		name     string
		readings []Reading
		want     []string
	}{
		{"startup and unchanged", []Reading{list(2, "Alex", "Sam"), list(3, "Sam", "Alex")}, nil},
		{"one alert per reading", []Reading{list(2), list(3, "Alex", "Sam"), list(4, "Lee", "Sam"), list(5)},
			[]string{"Alex and Sam joined. 2 online.", "Lee joined. Alex left. 2 online.", "Lee and Sam left. Nobody online."}},
		{"count between lists", []Reading{list(2, "Alex"), query(3, 2), list(4, "Alex", "Sam"), query(5, 1)},
			[]string{"2 online, up from 1.", "1 online, down from 2."}},
		{"complete and partial samples", []Reading{list(2, "Alex"), query(3, 2, "Alex", "Sam"), query(4, 3, "Alex"), query(5, 3, "Lee")},
			[]string{"Sam joined. 2 online.", "3 online, up from 2."}},
		{"busy reading", []Reading{list(2), list(3, "Alex", "Sam", "Lee", "Mara")}, []string{"Alex, Sam and 2 others joined. 4 online."}},
		{"same account", []Reading{list(2, "Alex"), renamed}, nil},
		{"duplicate names", []Reading{list(2, "Alex", "Alex"), list(3, "Alex")}, []string{"1 online, down from 2."}},
		{"unavailable then recovered", []Reading{list(2, "Alex"), failed, list(4), list(5, "Lee")}, []string{"Alex left. Nobody online.", "Lee joined. 1 online."}},
		{"restart and replacement", []Reading{list(2, "Alex"), restarted, replaced}, nil},
		{"late and simultaneous", []Reading{list(2), list(4, "Alex"), list(3), list(5, "Alex"), list(5, "Sam"), list(6, "Alex"), list(7)},
			[]string{"Alex joined. 1 online.", "Alex left. Nobody online."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			s := &Service{readings: map[string]*Reading{}, PlayerChange: func(_ string, _ *Reading, _ int64, message string) {
				got = append(got, message)
			}}
			for _, reading := range tc.readings {
				s.store("server", &reading)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("alerts %q, want %q", got, tc.want)
			}
		})
	}
}
