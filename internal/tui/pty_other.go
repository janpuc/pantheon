//go:build !unix

package tui

import (
	"context"
	"os"
)

func buildLocalShellEnv() []string {
	env := os.Environ()
	env = append(env,
		"PAGER=cat",
		"GIT_PAGER=cat",
		"NO_COLOR=1",
		"TERM=dumb",
		"PANTHEON_NONINTERACTIVE=1",
	)
	return env
}

func runLocalShellPTY(_ context.Context, _, _, _ string) (LocalShellResult, bool, error) {
	return LocalShellResult{}, false, nil
}
