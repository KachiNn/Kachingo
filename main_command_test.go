package main

import (
	"net/http"
	"net/http/httptest"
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

func TestLegacyTaskAPIRouteRequiresExplicitEnablement(t *testing.T) {
	store := testStore(t)
	for _, enabled := range []bool{false, true} {
		mux := http.NewServeMux()
		registerLegacyTaskAPI(mux, store, enabled)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/tasks", nil))
		if enabled && response.Code != http.StatusOK {
			t.Errorf("enabled route status=%d, want %d", response.Code, http.StatusOK)
		}
		if !enabled && response.Code != http.StatusNotFound {
			t.Errorf("disabled route status=%d, want %d", response.Code, http.StatusNotFound)
		}
	}
}
