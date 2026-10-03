package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func TestConfigCapabilityUnavailableAndUnsupported(t *testing.T) {
	for _, mode := range []string{"offline", "unmanaged", "restore_only", "credentials_unavailable"} {
		t.Run(mode, func(t *testing.T) {
			s, token, admin := testAdmin(t)
			cause, code := ErrConfigUnsupported, "unsupported"
			switch mode {
			case "offline":
				cause, code = ErrConfigUnavailable, "unavailable"
			case "unmanaged":
				dial(t, s, token, "unmanaged")
			case "restore_only":
				dialRestore(t, s, token, "restore-only", false, false)
			case "credentials_unavailable":
				dial(t, s, token, "credentials-unavailable")
				s.credentialError.Store(true)
				cause, code = ErrConfigUnavailable, "unavailable"
			}
			_, err := s.ConfigCommand(context.Background(), "1", shared.ConfigCommand{Action: "inspect"})
			if !errors.Is(err, cause) || !errors.Is(err, ErrConfigNotSent) || configFailureCode(err) != code {
				t.Fatalf("incorrect pre-dispatch capability result: %v", err)
			}
			if cause == ErrConfigUnsupported && errors.Is(err, ErrConfigUnavailable) {
				t.Fatal("unsupported capability reported as a transient channel failure")
			}
			cookie, _ := login(t, s, admin)
			response := adminRequest(t, s, "GET", configAdminPath, "", cookie, "", nil)
			var body struct {
				Code string `json:"code"`
			}
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != http.StatusServiceUnavailable || body.Code != code {
				t.Fatalf("incorrect configuration response: status=%d code=%s", response.StatusCode, body.Code)
			}
			if mode != "credentials_unavailable" {
				expectStatus(t, adminRequest(t, s, "GET", configAdminPath+"/operations", "", cookie, "", nil), http.StatusOK)
			}
			operations, err := s.control.ListConfigOperations(context.Background(), "1", 100)
			if err != nil || len(operations) != 0 {
				t.Fatal("reading unsupported configuration created an operation", err)
			}
		})
	}
}

func TestConfigCapabilityRejectsUnsentPrepareWithoutUnknownOutcome(t *testing.T) {
	s, token, admin := testAdmin(t)
	dial(t, s, token, "unmanaged")
	cookie, session := login(t, s, admin)
	input := configAdminInput()
	input.SecretValues = []shared.ConfigSecretInput{}
	input.Changes[0].Secrets = []shared.ConfigSecretPatch{}
	input.Changes[0].Fields = []shared.ConfigFieldPatch{{Path: "localPort", Value: json.RawMessage("8080")}}
	if err := validateConfigCreate(input); err != nil {
		t.Fatal("invalid test request", err)
	}
	response := adminRequest(t, s, "POST", configAdminPath+"/operations", configBody(t, input), cookie, session.CSRF, nil)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("unexpected prepare status: %d", response.StatusCode)
	}
	result := decodeConfigResponse(t, response)
	if result.Code != "unsupported" || result.Operation == nil || result.Operation.State != "rejected" {
		t.Fatalf("unnegotiated prepare was not safely rejected: %+v", result)
	}
	active, err := s.control.ListActiveConfigOperations(context.Background(), "", 100)
	if err != nil || len(active) != 0 {
		t.Fatal("unsent prepare retained an active operation", err)
	}
}
