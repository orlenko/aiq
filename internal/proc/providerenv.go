package proc

import (
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
)

const (
	claudeToken        = "CLAUDE_CODE_OAUTH_TOKEN"
	claudeTokenMarker  = "AIQ_CLAUDE_TOKEN_SHA256"
	claudeDialog       = "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"
	claudeDialogMarker = "AIQ_CLAUDE_ACCOUNT_SWITCH"
)

// WithClaudeAccountSwitch respects an explicit setting, including 0 or
// an empty value. Mark only our own addition so nested launches can undo it.
func WithClaudeAccountSwitch(env []string) []string {
	for _, kv := range env {
		if EnvNamed(kv, claudeDialog) {
			return env
		}
	}
	return append(env, claudeDialog+"=1", claudeDialogMarker+"=1")
}

// WithoutClaudeAccountSwitch removes only the parent takeover's opt-in.
// Call before dropping AIQ_ variables, while the marker is still present.
func WithoutClaudeAccountSwitch(env []string) []string {
	if !slices.Contains(env, claudeDialogMarker+"=1") {
		return env
	}
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return kv == claudeDialog+"=1" || kv == claudeDialogMarker+"=1"
	})
}

// WithClaudeToken marks the value aiq supplied at launch. The parent session
// may outlive rotation or deletion of its token file. A fingerprint lets us
// recognize the original value without storing another copy of the secret.
func WithClaudeToken(env []string, token string) []string {
	return append(env, claudeToken+"="+token, claudeTokenMarker+"="+tokenFingerprint(token))
}

func tokenFingerprint(token string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
}

// ProviderEnv starts a new provider launch without the parent account's
// setup token. Explicit auth inheritance can keep a caller-supplied override,
// including one set inside a token session. Never forward the parent marker.
func ProviderEnv(inheritAuthEnv bool) []string {
	env := WithoutClaudeAccountSwitch(os.Environ())
	token := os.Getenv(claudeToken)
	if !inheritAuthEnv || token == "" || os.Getenv(claudeTokenMarker) == tokenFingerprint(token) {
		return SanitizeEnv(env, claudeTokenMarker, claudeToken)
	}
	return SanitizeEnv(env, claudeTokenMarker)
}
