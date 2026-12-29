package client

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"
)

// Settings are the provider blocks of the perles config: the maps under
// "orchestration" that belong to a provider rather than to perles, by block
// name, e.g. {"amp": {"model": "opus", "mode": "smart"}}. A setting is
// addressed by its path below "orchestration", "<block>.<key>".
type Settings map[string]any

// String returns the string setting at path, or "" when it is not set. Like
// the rest of the config, a number or a boolean is converted.
func (s Settings) String(path string) string {
	var v string
	if err := mapstructure.WeakDecode(s.value(path), &v); err != nil {
		return ""
	}
	return v
}

// StringMap returns the string map at path, or nil when it is not set.
func (s Settings) StringMap(path string) map[string]string {
	var v map[string]string
	if err := mapstructure.WeakDecode(s.value(path), &v); err != nil {
		return nil
	}
	return v
}

func (s Settings) value(path string) any {
	block, key, _ := strings.Cut(path, ".")
	values, _ := s[block].(map[string]any)
	return values[key]
}

// ConfigKey is one config key of a provider.
type ConfigKey struct {
	// Path is the key's path below "orchestration": "<block>.<key>". The block
	// is the provider's client type, or starts with it ("claude_worker").
	Path string
	// Default is the value used when the config does not set the key; "" means
	// that the provider decides.
	Default string
	// Allowed lists the accepted values. Empty accepts any value.
	Allowed []string
	// Map marks a map of strings, such as environment variables. Default and
	// Allowed do not apply to it.
	Map bool
}

// ExtensionsFunc builds the Config.Extensions of a process with the given role
// from the provider's settings.
type ExtensionsFunc func(role AgentProviderRole, settings Settings) map[string]any

// registration is what a provider package registered.
type registration struct {
	factory    func() HeadlessClient
	keys       []ConfigKey
	extensions ExtensionsFunc
}

// RegisterOption configures RegisterClient.
type RegisterOption func(*registration)

// WithConfigKeys declares the provider's config keys. Perles loads them, applies
// their defaults and validates them.
func WithConfigKeys(keys ...ConfigKey) RegisterOption {
	return func(r *registration) { r.keys = keys }
}

// WithExtensions replaces how settings become Config.Extensions, for a provider
// whose settings depend on the role. By default every config key that is set is
// passed on under its path, the same for every role.
func WithExtensions(fn ExtensionsFunc) RegisterOption {
	return func(r *registration) { r.extensions = fn }
}

// ConfigKeys returns the config keys of every registered provider, sorted by path.
func ConfigKeys() []ConfigKey {
	var keys []ConfigKey
	for _, r := range clientRegistry {
		keys = append(keys, r.keys...)
	}
	slices.SortFunc(keys, func(a, b ConfigKey) int { return strings.Compare(a.Path, b.Path) })
	return keys
}

// DefaultSettings returns the settings of a config that sets none.
func DefaultSettings() Settings {
	settings := Settings{}
	for _, k := range ConfigKeys() {
		if k.Default == "" {
			continue
		}
		block, key, _ := strings.Cut(k.Path, ".")
		values, ok := settings[block].(map[string]any)
		if !ok {
			values = map[string]any{}
			settings[block] = values
		}
		values[key] = k.Default
	}
	return settings
}

// Validate checks the settings against the registered config keys. The error
// starts with the path of the key.
func (s Settings) Validate() error {
	for _, k := range ConfigKeys() {
		if k.Map || len(k.Allowed) == 0 {
			continue
		}
		if v := s.String(k.Path); v != "" && !slices.Contains(k.Allowed, v) {
			return fmt.Errorf("%s must be one of %q, got %q", k.Path, k.Allowed, v)
		}
	}
	return nil
}

// ExtensionsFor builds the Config.Extensions of a clientType process with the
// given role. They are empty for a client type that is not registered.
func ExtensionsFor(clientType ClientType, role AgentProviderRole, settings Settings) map[string]any {
	r, ok := clientRegistry[clientType]
	if !ok {
		return map[string]any{}
	}
	if r.extensions != nil {
		return r.extensions(role, settings)
	}
	extensions := map[string]any{}
	for _, k := range r.keys {
		if k.Map {
			if v := settings.StringMap(k.Path); len(v) > 0 {
				extensions[k.Path] = v
			}
		} else if v := settings.String(k.Path); v != "" {
			extensions[k.Path] = v
		}
	}
	return extensions
}

// RegisteredClients returns all registered client types, sorted.
func RegisteredClients() []ClientType {
	return slices.Sorted(maps.Keys(clientRegistry))
}
