package main

import (
	"flag"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// The server limits each workflow by default (Q8); a flag of 0 removes that limit.
func TestServerBudgetFlags(t *testing.T) {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	get := budgetFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if got, want := get(), (store.Budget{MaxRuntime: 60 * time.Minute, MaxClaims: 6, MaxSameCause: 2}); got != want {
		t.Fatalf("default budget = %+v, want %+v", got, want)
	}

	fs = flag.NewFlagSet("server", flag.ContinueOnError)
	get = budgetFlags(fs)
	if err := fs.Parse([]string{"-budget-runtime=0", "-budget-claims=10", "-budget-same-cause=0"}); err != nil {
		t.Fatal(err)
	}
	if got, want := get(), (store.Budget{MaxClaims: 10}); got != want {
		t.Fatalf("budget = %+v, want %+v", got, want)
	}
}
