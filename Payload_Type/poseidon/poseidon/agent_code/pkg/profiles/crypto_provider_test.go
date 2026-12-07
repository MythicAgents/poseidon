//go:build (linux || darwin) && (http || tcp)

package profiles

import "testing"

func TestProviderSelectionIsOpaqueAndOptional(t *testing.T) {
	name, config, err := parseProviderSelection([]byte(`{"crypto_provider":"alternate","crypto_provider_config":"opaque-material","port":4444}`))
	if err != nil || name != "alternate" || config != "opaque-material" {
		t.Fatalf("selection = %q, %q, %v", name, config, err)
	}
	if name, config, err = parseProviderSelection([]byte(`{"port":4444}`)); err != nil || name != "" || config != "" {
		t.Fatalf("configuration without a provider = %q, %q, %v", name, config, err)
	}
	for _, data := range []string{`{"crypto_provider":17}`, `{"crypto_provider_config":17}`, `{"crypto_provider":null}`} {
		if _, _, err := parseProviderSelection([]byte(data)); err == nil {
			t.Fatalf("non-string provider field accepted: %s", data)
		}
	}
}
