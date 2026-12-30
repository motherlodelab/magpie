package sync

import (
	"errors"
	"strings"
	"testing"
)

func TestSecretGuard_BlocksFilesAndPrefixes(t *testing.T) {
	t.Parallel()

	forbiddenPaths := []string{
		"keys.json",
		"profiles.json",
		"sessions.json",
		"webhooks.json",
		"desktop.json",
		"config.yaml",
		"config.yml",
		"cache.db",
		"schemas/bad\x00name.yaml",
		".env",
		".env.local",
		".env.production",
		"prod.env",
		"cert.pem",
		"private.key",
		"schemas/my-secret.yaml",
		"schemas/api_token.json",
		"tokens/foo.json",
		"SECRETS/bar.yaml",
		"../outside.json",
		"schemas/../../etc/passwd",
		"/etc/passwd",
		`schemas\p.yaml`,
		"",
	}
	for _, p := range forbiddenPaths {
		if !IsForbiddenPath(p) {
			t.Errorf("IsForbiddenPath(%q) = false, want true", p)
		}
		err := ScanContentForSecrets(p, []byte(`{"ok":true}`))
		if !errors.Is(err, ErrSecretRefused) {
			t.Errorf("ScanContentForSecrets(%q) err = %v, want ErrSecretRefused", p, err)
		}
	}

	allowedPaths := []string{
		"projects.json",
		"schemas/product.yaml",
		"schemas/catalog.json",
		"packs/selectors.json",
		"pipelines/docs.magpie.yaml",
		"datasets/run-1.jsonl",
	}
	for _, p := range allowedPaths {
		if IsForbiddenPath(p) {
			t.Errorf("IsForbiddenPath(%q) = true, want false", p)
		}
	}

	secretPayloads := []struct {
		name    string
		payload string
	}{
		{"anthropic_testsecret", `description: "sk-ant-testsecret123"`},
		{"anthropic_api03", `{"desc": "leaked sk-ant-api03-leak here"}`},
		{"openai_sk", `note: sk-proj1234567890`},
		{"magpie_mgp", `token=mgp_live123456`},
		{"webhook_whsec", `signing: whsec_abcdef123456`},
		{"aws_akia", `access: AKIAIOSFODNN7EXAMPLE`},
		{"github_ghp", `auth: ghp_1234567890abcdef`},
		{"github_pat", `auth: github_pat_1234567890abcdef`},
	}
	for _, tc := range secretPayloads {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ScanContentForSecrets("schemas/p.yaml", []byte(tc.payload))
			if !errors.Is(err, ErrSecretRefused) {
				t.Fatalf("ScanContentForSecrets(%s) err = %v, want ErrSecretRefused", tc.name, err)
			}
			// Never echo the raw secret material in the error string.
			for _, leak := range []string{"sk-ant-testsecret123", "sk-ant-api03-leak", "sk-proj1234567890", "mgp_live123456", "whsec_abcdef123456", "AKIAIOSFODNN7EXAMPLE", "ghp_1234567890abcdef", "github_pat_1234567890abcdef"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error message leaked secret substring %q: %v", leak, err)
				}
			}
		})
	}

	cleanPayloads := []string{
		`{"name":"desktop-monitor","description":"ask-something-very-long about task-123456789"}`,
		`type: object` + "\n" + `properties:` + "\n" + `  sku: {type: string}` + "\n",
	}
	for _, payload := range cleanPayloads {
		if err := ScanContentForSecrets("schemas/clean.yaml", []byte(payload)); err != nil {
			t.Errorf("ScanContentForSecrets(clean) unexpected error: %v", err)
		}
	}
}
