package queue

import (
	"math"
	"testing"
)

func TestCheckTelemetryVerifyFields(t *testing.T) {
	if err := checkTelemetry(&DoneTelemetry{Verifies: 2, VerifySeconds: 12.5}); err != nil {
		t.Fatalf("checkTelemetry(valid verify) = %v", err)
	}
	if err := checkTelemetry(&DoneTelemetry{Verifies: -1}); err == nil {
		t.Fatal("checkTelemetry(negative Verifies) expected error")
	}
	if err := checkTelemetry(&DoneTelemetry{VerifySeconds: -1}); err == nil {
		t.Fatal("checkTelemetry(negative VerifySeconds) expected error")
	}
	if err := checkTelemetry(&DoneTelemetry{VerifySeconds: math.NaN()}); err == nil {
		t.Fatal("checkTelemetry(NaN VerifySeconds) expected error")
	}
}
