package web

import (
	"slices"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/dbtest"
)

func TestPeopleTellsNamesakesApart(t *testing.T) {
	db := dbtest.Open(t)
	var me string
	for _, u := range [][2]string{{"me@floox.test", "Alex"}, {"b@floox.test", "Sam"}, {"a@floox.test", "sam"}, {"c@floox.test", "Kim"}} {
		user, err := auth.AddUser(t.Context(), db, u[0], u[1], false)
		if err != nil {
			t.Fatal(err)
		}
		if me == "" {
			me = user.ID
		}
	}
	people, err := People(t.Context(), db, me)
	var names []string
	for _, p := range people {
		names = append(names, p.Name)
	}
	if want := []string{"Kim", "sam (a@floox.test)", "Sam (b@floox.test)"}; err != nil || !slices.Equal(names, want) {
		t.Fatalf("%q %v", names, err)
	}
}
