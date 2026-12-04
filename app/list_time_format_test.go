package app

import (
	"context"
	"encoding/json"
	"github.com/godwit-email/godwit/internal/i18n"
	"testing"
	"time"

	"github.com/godwit-email/godwit/core/coretest"
)

func TestSettingsListTimeToggle(t *testing.T) {
	h, _ := withAccount(t)
	h.openSettings("general")
	label := i18n.T("settings.list_time_12_hour")
	h.click(label)
	h.until("12-hour preference saved", func() bool {
		st, err := h.env.Svc.GetSettings(context.Background())
		return err == nil && st.ListTime12Hour
	})
	h.click(label)
	h.until("24-hour preference saved", func() bool {
		st, err := h.env.Svc.GetSettings(context.Background())
		return err == nil && !st.ListTime12Hour
	})
}

func TestListTimeFormats(t *testing.T) {
	now := time.Date(2026, 10, 9, 23, 59, 0, 0, time.Local)
	for _, tc := range []struct {
		hour, minute       int
		twelve, twentyFour string
	}{
		{0, 0, "12:00 AM", "00:00"},
		{1, 5, "1:05 AM", "01:05"},
		{12, 0, "12:00 PM", "12:00"},
		{13, 5, "1:05 PM", "13:05"},
		{23, 59, "11:59 PM", "23:59"},
	} {
		date := time.Date(2026, 10, 9, tc.hour, tc.minute, 0, 0, now.Location())
		if got := listTimeFormat(now, date, true); got != tc.twelve {
			t.Errorf("12-hour: got %q, want %q", got, tc.twelve)
		}
		if got := listTimeFormat(now, date, false); got != tc.twentyFour {
			t.Errorf("24-hour: got %q, want %q", got, tc.twentyFour)
		}
		// Representing the same instant in another zone must not change display.
		if got := listTimeFormat(now, date.In(time.FixedZone("other", 5*60*60)), true); got != tc.twelve {
			t.Errorf("timezone: got %q, want %q", got, tc.twelve)
		}
	}
	for _, days := range []int{-1, -3, -9, -400} {
		date := now.AddDate(0, 0, days)
		if got, want := listTimeFormat(now, date, true), listTime(now, date); got != want {
			t.Errorf("older date: got %q, want %q", got, want)
		}
	}
}

func TestMailListTwelveHourSetting(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	st := h.app.settings
	if err := json.Unmarshal([]byte(`{"ListTime12Hour":true}`), &st); err != nil {
		t.Fatal(err)
	}
	h.app.changeSettings(st)
	date := h.clock.Now().Add(-time.Hour)
	h.deliverOne(accs[0], coretest.Msg("bob@example.com", accs[0].Email, "Time preference", "body", coretest.Date(date)))
	h.waitMail("the dated inbox row", func() bool { return len(h.items()) == 1 })
	h.see(date.Format("3:04 PM"))
	st = h.app.settings
	st.ListTime12Hour = false
	h.app.changeSettings(st)
	h.see(date.Format("15:04"))
}
