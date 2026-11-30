package main

import (
	"strings"
	"testing"
)

func TestRunSubcommandRejectsUnknownCommand(t *testing.T) {
	handled, err := runSubcommand([]string{"stats"})
	if !handled || err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("runSubcommand() = (%t, %v), want handled command error", handled, err)
	}
}

func TestRunSubcommandWithoutArgumentsStartsServer(t *testing.T) {
	handled, err := runSubcommand(nil)
	if handled || err != nil {
		t.Fatalf("runSubcommand(nil) = (%t, %v), want no subcommand", handled, err)
	}
}
