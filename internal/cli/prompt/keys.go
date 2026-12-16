package prompt

// Key names one prompt's answer. A program that answers prompts without a
// terminal supplies each answer under its key, so a key is a contract: never
// rename one, and never let two prompts share one.
type Key string

const (
	KeyBackendURL     Key = "backend_url"
	KeyCoreURL        Key = "core_url"
	KeyOrganization   Key = "organization"
	KeyConfirm        Key = "confirm"
	KeyAdoptExisting  Key = "adopt_existing"
	KeyAgentID        Key = "agent_id"
	KeyAPIKey         Key = "api_key"
	KeyPrivateKeyPath Key = "private_key_path"
)

// Keys lists every prompt key.
func Keys() []Key {
	return []Key{KeyBackendURL, KeyCoreURL, KeyOrganization, KeyConfirm,
		KeyAdoptExisting, KeyAgentID, KeyAPIKey, KeyPrivateKeyPath}
}
