package calfmt

import (
	"testing"
	"time"

	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/stretchr/testify/assert"
)

func TestRecurrence(t *testing.T) {
	t.Cleanup(func() { i18n.SetLanguage("zh-CN") })
	tue := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)   // a Tuesday
	dec10 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) // a Thursday
	cases := []struct {
		lang, rule string
		start      time.Time
		want       string
	}{
		{"en", "FREQ=WEEKLY;BYDAY=TU,WE,TH", tue, "Weekly on Tuesday, Wednesday, Thursday"},
		{"en", "FREQ=WEEKLY;BYDAY=TH,TU,WE", tue, "Weekly on Tuesday, Wednesday, Thursday"},
		{"en", "FREQ=DAILY", tue, "Daily"},
		{"en", "FREQ=DAILY;INTERVAL=3", tue, "Every 3 days"},
		{"en", "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO", tue, "Every 2 weeks on Monday"},
		{"en", "FREQ=WEEKLY", tue, "Weekly on Tuesday"},
		{"en", "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR", tue, "Every weekday (Monday to Friday)"},
		{"en", "FREQ=MONTHLY;BYDAY=2TU", tue, "Monthly on the second Tuesday"},
		{"en", "FREQ=MONTHLY;BYDAY=TU;BYSETPOS=-1", tue, "Monthly on the last Tuesday"},
		{"en", "FREQ=MONTHLY", dec10, "Monthly on day 10"},
		{"en", "FREQ=MONTHLY;BYMONTHDAY=-1", dec10, "Monthly on the last day"},
		{"en", "FREQ=YEARLY", dec10, "Annually on December 10"},
		{"en", "FREQ=YEARLY;BYMONTH=11;BYDAY=4TH", dec10, "Annually on the fourth Thursday of November"},
		{"en", "FREQ=DAILY;COUNT=5", tue, "Daily, 5 times"},
		{"en", "FREQ=WEEKLY;BYDAY=TU;UNTIL=20261231T225959Z", tue, "Weekly on Tuesday, until Dec 31, 2026"},
		{"en", "FREQ=HOURLY", tue, "FREQ=HOURLY"},
		{"en", "", tue, ""},
		{"en", "nonsense", tue, "nonsense"},
		{"zh-Hans", "FREQ=WEEKLY;BYDAY=TU,WE,TH", tue, "每周的星期二、星期三、星期四"},
		{"zh-Hans", "FREQ=MONTHLY;BYDAY=2TU", tue, "每月的第二个星期二"},
		{"zh-Hans", "FREQ=YEARLY", dec10, "每年的12月10日"},
		{"tr", "FREQ=WEEKLY;BYDAY=TU,WE,TH", tue, "Her hafta: Salı, Çarşamba, Perşembe"},
		{"ru", "FREQ=MONTHLY;BYDAY=2WE", tue, "Ежемесячно: вторая среда"},
		{"ru", "FREQ=MONTHLY;BYDAY=2TU", tue, "Ежемесячно: второй вторник"},
		{"de", "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO", tue, "Alle 2 Wochen am Montag"},
	}
	for _, tc := range cases {
		i18n.SetLanguage(tc.lang)
		assert.Equal(t, tc.want, Recurrence(tc.rule, tc.start), "%s %s", tc.lang, tc.rule)
	}
}
