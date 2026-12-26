package main

import (
	"context"
	"slices"
	"testing"
)

func TestDailyJobSweepsTheBuilder(t *testing.T) {
	var seen []string
	dailyWithBuildSweep(func(context.Context) { seen = append(seen, "daily") },
		func(context.Context) { seen = append(seen, "sweep") })(context.Background())
	if !slices.Equal(seen, []string{"daily", "sweep"}) {
		t.Errorf("%v", seen)
	}
}
