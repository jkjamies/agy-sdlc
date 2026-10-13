package secretscan

import (
	"reflect"
	"strings"
	"testing"
)

// Built at run time so the test file itself holds nothing a scanner flags.
var (
	ghToken = "ghs_" + strings.Repeat("a1B2", 9)
	pemKey  = "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIE...\n-----END RSA PRIVATE KEY-----\n"
	gcpKey  = "AIza" + strings.Repeat("Sy0_", 8) + "abc"
)

func TestAddedFindsNewCredentials(t *testing.T) {
	after := []byte("const token = \"" + ghToken + "\"\n" + pemKey + "key: " + gcpKey + "\n")
	want := []string{"GitHub token", "Google API key", "private key"}
	if got := Added(nil, after); !reflect.DeepEqual(got, want) {
		t.Fatalf("Added() = %v, want %v", got, want)
	}
}

func TestAddedIgnoresCredentialsTheFileAlreadyHeld(t *testing.T) {
	fixture := []byte("// fake key for tests\n" + pemKey)
	if got := Added(fixture, append(fixture, "more\n"...)); len(got) != 0 {
		t.Fatalf("Added() = %v; the key was already there", got)
	}
	// A second, different token in the same file is new.
	other := "ghp_" + strings.Repeat("Zz9", 12)
	if got := Added([]byte(ghToken), []byte(ghToken+"\n"+other)); !reflect.DeepEqual(got, []string{"GitHub token"}) {
		t.Fatalf("Added() = %v", got)
	}
}

func TestAddedLeavesOrdinaryCodeAlone(t *testing.T) {
	code := []byte(`const sk = "sk-test"; // not a key
const header = "-----BEGIN CERTIFICATE-----";
const id = "AKIA-not-a-key"; const slack = "xoxb-";
`)
	if got := Added(nil, code); len(got) != 0 {
		t.Fatalf("Added() = %v", got)
	}
}
