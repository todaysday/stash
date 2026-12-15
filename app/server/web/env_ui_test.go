package web

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnvPageUsesOneGlobalApplyAction(t *testing.T) {
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)

	page := envPage{
		BaseURL:       "/stash",
		Title:         "Stash",
		PendingGroups: []string{"Browser profiles", "Credentials"},
		Affected:      []string{"publisher"},
		Apply:         true,
		Rollback:      true,
	}
	var body bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))

	html := body.String()
	require.Equal(t, 1, strings.Count(html, `value="apply">Apply pending changes`))
	require.NotContains(t, html, "Save &amp; Apply")
	require.Contains(t, html, "Pending groups: Browser profiles")
	require.Contains(t, html, "Rollback restores retained .env settings only.")
	require.Contains(t, html, "current saved files")
}

func TestProfileKeyFilterDoesNotAffectOtherWorkspaces(t *testing.T) {
	for _, group := range []string{"text_generator", "pin_generator", "uniqualizer", "publisher", "warmer", "analytics", "telegram"} {
		require.True(t, visibleEnvKey(group, "LEGACY_PATH", false), group)
	}
	require.True(t, visibleEnvKey("telegram", "PINPROFIT_TELEGRAM_TOPICS", false))
	require.True(t, visibleEnvKey("other", "LEGACY_PATH", true))
}
