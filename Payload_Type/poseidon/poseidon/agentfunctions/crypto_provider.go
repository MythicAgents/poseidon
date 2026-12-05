package agentfunctions

import (
	"context"
	"fmt"
	"regexp"
	"sort"

	agentstructs "github.com/MythicMeta/MythicContainer/agent_structs"
	"github.com/MythicMeta/MythicContainer/cryptoproviderstructs"
)

// BuildTarget uses Go target names, such as linux/arm64, independently of the
// host running the payload builder.
type BuildTarget struct {
	OS   string
	Arch string
}

// BuildProvider describes a client implementation available to payload builds.
// Providers register from their own source files, validate their own opaque
// configuration, and prepare any dependencies before Go compiles the payload.
// The scheme is also the agent-side factory name. Implementation choices such
// as a client backend come from the provider's own build parameters, which the
// hooks read from the build message.
type BuildProvider struct {
	Scheme         string
	BuildTag       string
	AdditionalTags func(BuildTarget, agentstructs.PayloadBuildMessage) ([]string, error)
	Validate       func(agentstructs.PayloadBuildMessage, string) error
	Prepare        func(context.Context, BuildTarget, agentstructs.PayloadBuildMessage) ([]string, error)
}

var buildProviders = map[string]BuildProvider{}
var providerIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var providerBuildTag = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.]*$`)

// Registration is performed during package initialization, like C2 profiles.
func registerBuildProvider(provider BuildProvider) {
	if !providerIdentifier.MatchString(provider.Scheme) || !providerBuildTag.MatchString(provider.BuildTag) || provider.Validate == nil {
		panic("invalid crypto build provider registration")
	}
	if _, present := buildProviders[provider.Scheme]; present {
		panic("duplicate crypto build provider: " + provider.Scheme)
	}
	buildProviders[provider.Scheme] = provider
}

// SupportedCryptoSchemes declares registered external client implementations.
// Built-in AES/none choices remain owned by the C2 profile definitions.
func SupportedCryptoSchemes() []string {
	schemes := make([]string, 0, len(buildProviders))
	for scheme := range buildProviders {
		schemes = append(schemes, scheme)
	}
	sort.Strings(schemes)
	return schemes
}

type providerBuildSelection struct {
	BuildProvider
	Config string
}

func (selection *providerBuildSelection) configureProfile(config map[string]interface{}) {
	config["crypto_provider"] = selection.Scheme
	config["crypto_provider_config"] = selection.Config
	config["AESPSK"] = ""
	config["encrypted_exchange_check"] = false
}

// Resolve every external selection before provider-specific validation. The
// shared builder treats configuration as opaque and leaves target and C2
// restrictions to the selected implementation. Validation has no side effects.
func validateProviderBuild(message agentstructs.PayloadBuildMessage) (map[int]*providerBuildSelection, error) {
	selections := map[int]*providerBuildSelection{}
	for index, profile := range message.C2Profiles {
		if _, present := profile.Parameters["AESPSK"]; !present {
			continue
		}
		argument, err := profile.GetCryptoArg("AESPSK")
		if err != nil {
			return nil, fmt.Errorf("invalid crypto provider argument: %w", err)
		}
		_, scheme, external, err := cryptoproviderstructs.ParseSelection(argument.Value)
		if err != nil {
			return nil, fmt.Errorf("unsupported crypto provider selection %q: %w", argument.Value, err)
		}
		if !external {
			continue
		}
		provider, present := buildProviders[scheme]
		if !present {
			return nil, fmt.Errorf("unsupported crypto provider scheme %q", scheme)
		}
		selections[index] = &providerBuildSelection{BuildProvider: provider, Config: argument.ProviderConfig}
	}
	for index := range message.C2Profiles {
		if selection := selections[index]; selection != nil {
			if err := selection.Validate(message, selection.Config); err != nil {
				return nil, err
			}
		}
	}
	return selections, nil
}

// Prepare each selected implementation once, in C2 profile order. Multiple
// profiles may use one implementation without repeating its native build.
func prepareProviderBuild(ctx context.Context, message agentstructs.PayloadBuildMessage, selections map[int]*providerBuildSelection, target BuildTarget) ([]string, []string, error) {
	var tags, env []string
	prepared, tagged := map[string]bool{}, map[string]bool{}
	for index := range message.C2Profiles {
		selection := selections[index]
		if selection == nil || prepared[selection.Scheme] {
			continue
		}
		prepared[selection.Scheme] = true
		if !tagged[selection.BuildTag] {
			tags = append(tags, selection.BuildTag)
			tagged[selection.BuildTag] = true
		}
		if selection.AdditionalTags != nil {
			additional, err := selection.AdditionalTags(target, message)
			if err != nil {
				return nil, nil, err
			}
			for _, tag := range additional {
				if !providerBuildTag.MatchString(tag) {
					return nil, nil, fmt.Errorf("invalid crypto provider build tag %q", tag)
				}
				if !tagged[tag] {
					tags = append(tags, tag)
					tagged[tag] = true
				}
			}
		}
		if selection.Prepare == nil {
			continue
		}
		providerEnv, err := selection.Prepare(ctx, target, message)
		if err != nil {
			return nil, nil, fmt.Errorf("prepare crypto provider %q: %w", selection.Scheme, err)
		}
		env = append(env, providerEnv...)
	}
	return tags, env, nil
}
