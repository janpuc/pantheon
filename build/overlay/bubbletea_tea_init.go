// Package tea is an empty stand-in for the Bubble Tea v1 tea_init.go file.
//
// Bubble Tea v1 calls lipgloss.HasDarkBackground() in its package init. That
// sends an OSC 11 background query and waits up to five seconds when the
// terminal never answers. Pantheon always sets an explicit background kind and
// colour profile in tui.ConfigureTerminal, so the probe only delays the start.
//
// The file replaces the upstream file at build time through the Go toolchain
// overlay flag. See scripts/go-overlay.sh.
package tea
