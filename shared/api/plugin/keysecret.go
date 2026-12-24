package plugin

import (
	"fmt"
	"time"
)

// The caller-context signing key contract shared by the event-gateway
// operator (which creates and rotates the key Secret) and the hub (which
// reads it to sign the X-Ainsel-Context-Token). Keeping the names in one
// place is what makes the two sides agree without a discovery protocol.
const (
	// KeySecretPrefix is the prefix of the key Secret's deterministic name.
	// The full name is KeySecretPrefix + <plugin id> + "-key".
	KeySecretPrefix = "ainsel-plugin-" // #nosec G101 -- secret name prefix, not a credential

	// KeySecretLabel and KeySecretLabelID label the key Secret so it is
	// recognisable and attributable without parsing the name.
	KeySecretLabel   = "ainsel.io/plugin-key" // #nosec G101 -- label key, not a credential
	KeySecretLabelID = "ainsel.io/plugin-id"  // #nosec G101 -- label key, not a credential

	// KeySlotCurrent and KeySlotPrevious are the Secret data keys holding
	// the plugin's signing key material. The file content under each key IS
	// the key material (an ASCII string of at least MinKeyBytes bytes);
	// consumers use the bytes as the HMAC key directly.
	KeySlotCurrent  = "current"
	KeySlotPrevious = "previous"

	// KeyRotatedAtAnnotation records when the last rotation happened
	// (RFC 3339). The hub keeps signing with the previous key until this is
	// at least one rotation grace window old, so a pod that has not yet
	// reloaded its mounted key does not start rejecting requests.
	KeyRotatedAtAnnotation = "ainsel.io/rotated-at"

	// KeyRotateAnnotation is the admin-facing trigger: set it to "true" on
	// the key Secret to ask the operator to rotate. The operator moves
	// current to previous, writes a fresh current, stamps rotated-at, and
	// removes the trigger.
	KeyRotateAnnotation = "ainsel.io/rotate-key"

	// MinKeyBytes is the minimum usable key size. The operator generates
	// MinKeyBytes random bytes; consumers reject anything shorter.
	MinKeyBytes = 32

	// KeyRotationGrace is how long a rotated-out key stays in the Secret
	// and in the hub's signing rotation: at least the token TTL plus the
	// time a kubelet takes to sync a reloaded mounted Secret. The operator
	// and the hub read this one value so the two can never disagree —
	// dropping the rotated-out key any sooner would 401 every request
	// during the pod-reload window.
	KeyRotationGrace = 10 * time.Minute
)

// KeySecretName returns the deterministic name of a plugin's caller-context
// signing key Secret. The name is a pure function of the plugin id, which is
// why the hub can fetch it with a single get and no label selector.
func KeySecretName(pluginID string) string {
	return fmt.Sprintf("%s%s-key", KeySecretPrefix, pluginID)
}
