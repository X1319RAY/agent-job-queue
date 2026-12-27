package adapter

import (
	"testing"
	"time"
)

func TestParseResetTime(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 0, 0, 0, time.FixedZone("worker", 9*60*60))
	for _, tt := range []struct {
		message string
		want    time.Duration
	}{
		{"Usage limit reached. Try again at 7:40 PM.", 40 * time.Minute},
		{"try again at 07:40 pm", 40 * time.Minute},
		{"try again at 6:40 PM", 23*time.Hour + 40*time.Minute},
		{"try again at 12:00 AM", 5 * time.Hour},
		{"try again at 12:00 PM", 17 * time.Hour},
		{"try again at 7:00 PM", 0},
		{"try again at 0:40 PM", 0},
		{"try again at 13:40 PM", 0},
		{"try again at 7:60 PM", 0},
		{"try again at 7:40 PMextra", 0},
		{"usage limit reached", 0},
	} {
		t.Run(tt.message, func(t *testing.T) {
			if got := parseResetTime(tt.message, now); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseResetTimeDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	// On the fall-back day, the next 12:30 AM is more than 24 hours away.
	now := time.Date(2026, 11, 1, 0, 45, 0, 0, loc)
	if got := parseResetTime("try again at 12:30 AM", now); got != 0 {
		t.Fatalf("got %v, want zero", got)
	}
	// 2:30 AM does not exist on the spring-forward day.
	now = time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	if got := parseResetTime("try again at 2:30 AM", now); got != 0 {
		t.Fatalf("got %v, want zero", got)
	}
}
