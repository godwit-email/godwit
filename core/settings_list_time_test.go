package core

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSettingsListTimePersists(t *testing.T) {
	dir := t.TempDir()
	s := settingsService(t, dir, "")
	st, err := s.GetSettings(t.Context())
	require.NoError(t, err)
	require.False(t, st.ListTime12Hour, "existing settings keep 24-hour time")
	for _, twelve := range []bool{true, false} {
		st.ListTime12Hour = twelve
		_, err = s.SetSettings(t.Context(), st)
		require.NoError(t, err)
		require.NoError(t, s.Close())
		s = settingsService(t, dir, "")
		st, err = s.GetSettings(t.Context())
		require.NoError(t, err)
		require.Equal(t, twelve, st.ListTime12Hour)
	}
}
