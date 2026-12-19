package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/config"
)

func pollConfig() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return configPollMsg{} })
}

func (m *Model) reloadConfig() tea.Cmd {
	if m.configPath == "" {
		return nil
	}
	info, err := os.Stat(m.configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return batchNonNil(pollConfig(), m.setNotice("Config: "+err.Error(), noticeTTL))
	}
	if info == nil && m.configFile == nil || info != nil && m.configFile != nil &&
		os.SameFile(info, m.configFile) && info.ModTime().Equal(m.configFile.ModTime()) && info.Size() == m.configFile.Size() {
		return pollConfig()
	}
	m.configFile = info
	cfg, err := config.LoadFromDir(filepath.Dir(m.configPath))
	if err != nil {
		return batchNonNil(pollConfig(), m.setNotice("Config: "+err.Error(), noticeTTL))
	}
	m.keys, m.uiCfg, m.localCfg = cfg.Keys, cfg.UI, cfg.Local
	m.haptics.setEnabled(cfg.UI.Haptics)
	m.bridge.SetGuardConfig(m.localCfg)
	m.autocompleteEnabled = cfg.UI.GhostText
	if !m.autocompleteEnabled {
		m.clearGhost()
	}
	m.inlineImagesEnabled = SupportsKittyGraphics(stdoutIsTTY(), cfg.UI.Images, m.isSSH, os.Getenv)
	if cfg.Theme != pick(m.theme.Light, "light", "dark") {
		ConfigureTerminal(cfg.Theme, stdoutIsTTY(), os.Getenv)
		m.theme = ThemeByName(cfg.Theme)
		applyComposerTheme(&m.composer, m.theme)
		m.setComposerMode(m.composerMode)
	}
	if m.palette.Open {
		m.refreshPaletteItems()
	}
	m.resizeLayout()
	m.refreshViewportContent()
	cmds := []tea.Cmd{pollConfig(), m.cmdFetchVisibleImages()}
	if len(cfg.KeyNotices) > 0 {
		cmds = append(cmds, m.setNotice("Keys: "+strings.Join(cfg.KeyNotices, " · "), noticeTTL))
	} else if m.client != nil && (m.client.BaseURL != cfg.ServerURL || m.client.Token != cfg.Token) {
		cmds = append(cmds, m.setNotice("Restart Pantheon to change the server connection", noticeTTL))
	}
	return batchNonNil(cmds...)
}
