package worktree

import (
	"encoding/base64"
	"fmt"
	"os"
)

// writeTempGitConfig writes a temporary git config that carries an
// `http.https://github.com/.extraheader = AUTHORIZATION: basic ...`
// directive for the given installation token. The file is created with
// mode 0600 so other users on the host cannot read it, and the returned
// cleanup func removes it.
//
// Callers point `GIT_CONFIG_GLOBAL` at the path; git then merges the
// extraHeader into every HTTPS request to github.com without the token
// touching argv (`ps aux`) or the on-disk origin URL.
func writeTempGitConfig(token string) (path string, cleanup func(), err error) {
	if token == "" {
		return "", func() {}, fmt.Errorf("writeTempGitConfig: empty token")
	}
	f, createErr := os.CreateTemp("", "symphony-gitconfig-*")
	if createErr != nil {
		return "", nil, fmt.Errorf("create tmp gitconfig: %w", createErr)
	}
	path = f.Name()
	cleanup = func() { _ = os.Remove(path) }

	if err := os.Chmod(path, 0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("chmod tmp gitconfig: %w", err)
	}

	body := fmt.Sprintf(
		"[http \"https://github.com/\"]\n\textraheader = AUTHORIZATION: basic %s\n",
		basicAuth("x-access-token", token),
	)
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("write tmp gitconfig: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("close tmp gitconfig: %w", err)
	}
	return path, cleanup, nil
}

// basicAuth encodes `user:pass` in base64 for HTTP Basic.
func basicAuth(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}
