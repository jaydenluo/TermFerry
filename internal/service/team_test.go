package service

import (
	"strings"
	"testing"
)

func TestSanitizeTeamText(t *testing.T) {
	text := "Check replication first\r\npostgres://alice:fixture-pw@sample.test/db\r\npassword=fixture-secret\r\nCookie: fixture-session\r\nBearer fixture-token\r\n-----BEGIN PRIVATE KEY-----\nfixture-key\n-----END PRIVATE KEY-----"
	clean := SanitizeTeamText(text)
	if !strings.HasPrefix(clean, "Check replication first\n") || !strings.Contains(clean, "sample.test/db") {
		t.Fatalf("lost summary context: %s", clean)
	}
	for _, secret := range []string{"fixture-pw", "fixture-secret", "fixture-session", "fixture-token", "fixture-key", "alice"} {
		if strings.Contains(clean, secret) {
			t.Fatalf("credential passed the sharing boundary: %s", secret)
		}
	}
	if got := SanitizeTeamText(`{"access_token":"credential","status":"healthy"}`); got != `{"access_token":"[redacted]","status":"healthy"}` {
		t.Fatalf("structured secret leaked: %s", got)
	}
	if clean != SanitizeTeamText(clean) {
		t.Fatal("server sanitizer did not preserve the reviewed preview")
	}
}
