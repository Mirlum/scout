package contract

import "regexp"

var (
	nodeIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	instanceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	nonceRe      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	keyIDRe      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionRe    = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$`)
)

// ValidNodeID reports whether s is a syntactically valid node_id.
func ValidNodeID(s string) bool { return nodeIDRe.MatchString(s) }

// ValidTaskID reports whether s is a syntactically valid task_id.
func ValidTaskID(s string) bool { return nodeIDRe.MatchString(s) }

// ValidInstanceID reports whether s is a 128-bit instance_id as lowercase hex.
func ValidInstanceID(s string) bool { return instanceIDRe.MatchString(s) }

// ValidNonce reports whether s is a 128-bit nonce as lowercase hex.
func ValidNonce(s string) bool { return nonceRe.MatchString(s) }

// ValidKeyID reports whether s is a SHA-256 key fingerprint as lowercase hex.
func ValidKeyID(s string) bool { return keyIDRe.MatchString(s) }

// ValidVersion reports whether s is a valid version string (binary version or
// similar). It accepts semver-like strings and prereleases.
func ValidVersion(s string) bool { return versionRe.MatchString(s) }

func checkNodeID(field, s string) error {
	if !ValidNodeID(s) {
		return invalid(CodeBadRequest, field, "must match [A-Za-z0-9_-]{1,64}")
	}
	return nil
}

func checkTaskID(field, s string) error {
	if !ValidTaskID(s) {
		return invalid(CodeBadRequest, field, "must match [A-Za-z0-9_-]{1,64}")
	}
	return nil
}

func checkInstanceID(field, s string, allowEmpty bool) error {
	if s == "" && allowEmpty {
		return nil
	}
	if !ValidInstanceID(s) {
		return invalid(CodeBadRequest, field, "must be 32 lowercase hex chars (128 bits)")
	}
	return nil
}

func checkKeyID(field, s string) error {
	if !ValidKeyID(s) {
		return invalid(CodeBadRequest, field, "must be 64 lowercase hex chars (SHA-256)")
	}
	return nil
}
