package cli

import (
	"strings"
	"testing"
)

func TestWithheldSecretsNotice(t *testing.T) {
	if got := withheldSecretsNotice(nil); got != "" {
		t.Fatalf("notice with nothing withheld: %q", got)
	}
	if got := withheldSecretsNotice([]string{"a\n\x1b[2K.env"}); strings.ContainsAny(got, "\n\x1b") {
		t.Fatalf("notice passes control characters through: %q", got)
	}
	got := withheldSecretsNotice([]string{".env", "a.pem", "b.pem", "c.pem", "d.pem", "id_rsa", "x.key"})
	for _, want := range []string{"left 7 uncommitted file(s)", ".env, a.pem, b.pem, c.pem, d.pem and 2 more", "--include", "can still open them"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice %q lacks %q", got, want)
		}
	}
}

func TestIncludedSecretsMatchesIncludeAsGitignoreLines(t *testing.T) {
	if includedSecrets(nil) != nil {
		t.Fatal("no --include should keep nothing")
	}
	kept, err := includedSecrets([]string{"config/.env", "*.pem"})([]string{".env", "config/.env", "certs/a.pem", "id_rsa"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{".env": false, "config/.env": true, "certs/a.pem": true, "id_rsa": false} {
		if kept[name] != want {
			t.Errorf("kept[%q] = %v, want %v", name, kept[name], want)
		}
	}
}
