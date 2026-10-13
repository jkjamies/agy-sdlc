package secretscan

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"reflect"
	"strings"
	"testing"
)

// Built at run time so the test file itself holds nothing a scanner flags.
var (
	ghToken = "ghs_" + strings.Repeat("a1B2", 9)
	gcpKey  = "AIza" + strings.Repeat("Sy0_", 8) + "abc"
)

func rsaPEM(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func TestAddedFindsNewCredentials(t *testing.T) {
	after := []byte("const token = \"" + ghToken + "\"\n" + rsaPEM(t) + "key: " + gcpKey + "\n")
	want := []string{"GitHub token", "Google API key", "private key"}
	if got := Added(nil, after); !reflect.DeepEqual(got, want) {
		t.Fatalf("Added() = %v, want %v", got, want)
	}
}

func TestAddedIgnoresCredentialsTheFileAlreadyHeld(t *testing.T) {
	fixture := []byte("// fake key for tests\n" + rsaPEM(t))
	if got := Added(fixture, append(fixture, "more\n"...)); len(got) != 0 {
		t.Fatalf("Added() = %v; the key was already there", got)
	}
	// A second, different token in the same file is new.
	other := "ghp_" + strings.Repeat("Zz9", 12)
	if got := Added([]byte(ghToken), []byte(ghToken+"\n"+other)); !reflect.DeepEqual(got, []string{"GitHub token"}) {
		t.Fatalf("Added() = %v", got)
	}
}

func TestANewKeyCantHideBehindAFixture(t *testing.T) {
	fixture := []byte(rsaPEM(t))
	// Every RSA key has the same header, so the whole block must count.
	if got := Added(fixture, append(append([]byte{}, fixture...), rsaPEM(t)...)); !reflect.DeepEqual(got, []string{"private key"}) {
		t.Fatalf("Added() = %v; a second key added beside a fixture must be found", got)
	}
}

func TestKeyBodiesWithoutHeadersAreFound(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	for name, der := range map[string][]byte{"pkcs1": x509.MarshalPKCS1PrivateKey(k), "pkcs8": pkcs8} {
		body := base64.StdEncoding.EncodeToString(der)
		if got := Added(nil, []byte("const k = '"+body+"'")); !reflect.DeepEqual(got, []string{"private key"}) {
			t.Errorf("%s body without a header: Added() = %v", name, got)
		}
	}
}

func TestTokensInsideIdentifiersAreFound(t *testing.T) {
	if got := Added(nil, []byte("x_"+ghToken)); !reflect.DeepEqual(got, []string{"GitHub token"}) {
		t.Fatalf("Added() = %v", got)
	}
}

func TestFound(t *testing.T) {
	if got := Found("Done. " + ghToken); !reflect.DeepEqual(got, []string{"GitHub token"}) {
		t.Fatalf("Found() = %v", got)
	}
	if got := Found("Added lastmod to the sitemap."); len(got) != 0 {
		t.Fatalf("Found() = %v", got)
	}
}

func TestAddedLeavesOrdinaryCodeAlone(t *testing.T) {
	code := []byte(`const sk = "sk-test"; // not a key
const header = "-----BEGIN CERTIFICATE-----";
const cert = "MIIDdzCCAl+gAwIBAgIUY29kZQ==";
const id = "AKIA-not-a-key"; const slack = "xoxb-";
`)
	if got := Added(nil, code); len(got) != 0 {
		t.Fatalf("Added() = %v", got)
	}
}
