//go:build (linux || darwin) && (http || tcp)

package profiles

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/cryptoprovider"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils"
)

// parseProviderSelection reads the crypto provider name and its opaque
// configuration from a profile's initial configuration. Both are optional and
// must be strings when present.
func parseProviderSelection(initialConfig []byte) (name, config string, err error) {
	var fields map[string]interface{}
	if err := json.Unmarshal(initialConfig, &fields); err != nil {
		return "", "", err
	}
	for key, target := range map[string]*string{"crypto_provider": &name, "crypto_provider_config": &config} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		text, valid := value.(string)
		if !valid {
			return "", "", fmt.Errorf("%s must be a string", key)
		}
		*target = text
	}
	return name, config, nil
}

// newProfileCryptoProvider returns a session for the crypto provider that a
// profile's initial configuration selects, or nil when it selects none. An
// invalid or uncompiled selection exits, as other invalid configuration does.
func newProfileCryptoProvider(initialConfig []byte, profile string) cryptoprovider.Session {
	name, config, err := parseProviderSelection(initialConfig)
	if err == nil && name == "" && config == "" {
		return nil
	}
	var session cryptoprovider.Session
	if err == nil {
		session, err = cryptoprovider.New(name, config, UUID)
	}
	if err != nil {
		utils.PrintDebug(fmt.Sprintf("invalid %s cryptographic provider: %v\n", profile, err))
		os.Exit(1)
	}
	return session
}
