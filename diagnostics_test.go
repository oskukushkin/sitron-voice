package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/emiago/diago"
	"github.com/emiago/sipgo/sip"
)

func TestSafeRegistrationFailureSurvivesDisabledRestart(t *testing.T) {
	store := FailureStore{Directory: t.TempDir()}
	if store.Last() != nil {
		t.Fatal("diagnosis exists before attempt")
	}
	response := sip.NewResponse(403, "synthetic-private-value")
	failure := RegistrationFailure("register", &diago.RegisterResponseError{RegisterRes: response})
	if failure.Code != "sip_forbidden" || failure.SIPStatus != 403 {
		t.Fatal(failure)
	}
	if err := store.Save(failure); err != nil {
		t.Fatal(err)
	}
	f, err := os.Stat(filepath.Join(store.Directory, "last-failure.json"))
	if err != nil || f.Mode().Perm() != 0600 {
		t.Fatal("diagnostic state permissions")
	}
	disabled := &Server{Diagnostics: store}
	for _, path := range []string{"/__voice_diagnostics", "/__voice_ready", "/api/voice/status"} {
		response := httptest.NewRecorder()
		disabled.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		switch path {
		case "/__voice_diagnostics":
			var body struct {
				Enabled     bool     `json:"enabled"`
				LastFailure *Failure `json:"last_failure"`
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Enabled ||
				body.LastFailure == nil || body.LastFailure.Code != "sip_forbidden" || strings.Contains(response.Body.String(), "synthetic-private-value") {
				t.Fatal("incorrect persisted diagnostic projection")
			}
		case "/__voice_ready":
			if response.Code != 503 {
				t.Fatal("disabled gateway returned ready")
			}
		default:
			if response.Code != 401 {
				t.Fatal("diagnostic exposed without auth")
			}
		}
	}
	if err := store.Save(Failure{Code: "untrusted-private-value", Stage: "register", At: failure.At}); err == nil {
		t.Fatal("unsafe diagnostic persisted")
	}
	store.Clear()
	if store.Last() != nil {
		t.Fatal("registered gateway would retain old failure")
	}
}

func TestRegistrationNetworkClassificationAndNilDependency(t *testing.T) {
	for _, fixture := range []struct {
		err  error
		code string
	}{
		{&net.DNSError{Name: "synthetic-private-value"}, "dns_failed"},
		{syscall.ECONNREFUSED, "tcp_refused"},
		{syscall.EACCES, "network_denied"},
		{context.DeadlineExceeded, "registration_timeout"},
	} {
		if got := RegistrationFailure("register", fmt.Errorf("synthetic transport: %w", fixture.err)); got.Code != fixture.code {
			t.Fatal(got)
		}
	}
	err := protectRegistration(t.Context(), func(context.Context) error {
		var response *sip.Response
		return fmt.Errorf("status %d", response.StatusCode)
	})
	if err == nil {
		t.Fatal("lost response treated as successful")
	}
}
