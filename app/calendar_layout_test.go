package app

import (
	"testing"
	"time"

	"github.com/godwit-email/godwit/core"
)

func timed(id int64, from, to time.Time) core.CalendarEvent {
	return core.CalendarEvent{ID: id, Start: from, End: to}
}

func allDay(id int64, from, to time.Time) core.CalendarEvent { // to excluded
	utc := func(d time.Time) time.Time { return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC) }
	return core.CalendarEvent{ID: id, AllDay: true, Start: utc(from), End: utc(to)}
}

func TestLayoutRowSplitsBarsAtWeeks(t *testing.T) {
	trip := allDay(1, dec(5), dec(9))                                          // Saturday 5th to Tuesday 8th
	first := layoutRow([]core.CalendarEvent{trip}, dec(0), 7, 0, false, false) // from Monday 30 November
	if len(first.pieces) != 1 {
		t.Fatalf("pieces %+v", first.pieces)
	}
	if p := first.pieces[0]; p.col != 5 || p.span != 2 || p.cutL || !p.cutR || !p.bar {
		t.Fatalf("the first week's piece %+v", p)
	}
	second := layoutRow([]core.CalendarEvent{trip}, dec(7), 7, 0, false, false)
	if p := second.pieces[0]; p.col != 0 || p.span != 2 || !p.cutL || p.cutR {
		t.Fatalf("the second week's piece %+v", p)
	}
}

func TestLayoutRowLanesAndMore(t *testing.T) {
	week := dec(7)
	evs := []core.CalendarEvent{
		allDay(1, dec(7), dec(12)), // Monday to Friday
		allDay(2, dec(9), dec(11)), // Wednesday and Thursday
	}
	for i := range 4 { // Thursday: four timed events
		evs = append(evs, timed(int64(10+i), calAt(dec(10), 9+i, 0), calAt(dec(10), 9+i, 30)))
	}
	evs = append(evs, timed(20, calAt(dec(8), 22, 0), calAt(dec(9), 1, 0))) // over midnight: a bar in a month
	l := layoutRow(evs, week, 7, 4, false, false)
	var bar1 []lanePiece
	for _, p := range l.pieces {
		if p.ev.ID == 1 {
			bar1 = append(bar1, p)
		}
	}
	if len(bar1) != 1 || bar1[0].slot != 0 || bar1[0].span != 5 {
		t.Fatalf("the long bar %+v: not one piece in the first lane", bar1)
	}
	// Thursday has the 2 bars and 4 timed events, in lanes 0 to 5 (the bar
	// over Tuesday's midnight takes lane 1 on Wednesday, pushing the second
	// bar to lane 2): more than 4 lanes, so 3 show and "+3 more".
	if l.more[3] != 3 {
		t.Fatalf("Thursday's more %d, want 3 (%v)", l.more[3], l.more)
	}
	if l.more[0] != 0 || l.more[4] != 0 {
		t.Fatalf("more on days that fit: %v", l.more)
	}
	shown := 0
	for _, p := range l.pieces {
		if p.col <= 3 && 3 < p.col+p.span {
			shown++
		}
	}
	if shown != 3 {
		t.Fatalf("%d pieces on Thursday, want 3", shown)
	}
	onlyBars := layoutRow(evs, week, 7, 0, true, true)
	for _, p := range onlyBars.pieces {
		if !p.ev.AllDay {
			t.Fatalf("a week's all-day row has timed %+v (it is no bar in a week)", p.ev)
		}
	}
}

func TestLayoutDayOverlap(t *testing.T) {
	d := dec(11)
	bs := layoutDay([]core.CalendarEvent{
		timed(1, calAt(d, 13, 0), calAt(d, 14, 0)),
		timed(2, calAt(d, 13, 30), calAt(d, 14, 30)),
		timed(3, calAt(d, 14, 0), calAt(d, 15, 0)),
		timed(4, calAt(d, 16, 0), calAt(d, 17, 0)),
		timed(5, calAt(d, 18, 0), calAt(d, 18, 10)), // short: laid out 20 minutes long
		timed(6, calAt(d, 18, 15), calAt(d, 18, 30)),
		timed(7, calAt(d, -1, 0), calAt(d, 1, 0)), // from the day before: clipped
	}, d)
	got := map[int64][3]float64{}
	for _, b := range bs {
		got[b.ev.ID] = [3]float64{float64(b.col), float64(b.cols), b.top}
	}
	want := map[int64][3]float64{
		1: {0, 2, 780}, 2: {1, 2, 810}, 3: {0, 2, 840},
		4: {0, 1, 960},
		5: {0, 2, 1080}, 6: {1, 2, 1095},
		7: {0, 1, 0},
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("event %d: col, cols, top %v, want %v", id, got[id], w)
		}
	}
}

func TestCalendarSpans(t *testing.T) {
	from, to := span(calMonth, dec(10), time.Monday)
	if !from.Equal(dec(0)) || !to.Equal(time.Date(2027, 1, 4, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("December's grid %v – %v", from, to)
	}
	if from, to := span(calWeek, dec(10), time.Sunday); !from.Equal(dec(6)) || !to.Equal(dec(13)) {
		t.Fatalf("a Sunday-first week %v – %v", from, to)
	}
	if got := step(calMonth, time.Date(2027, 1, 31, 0, 0, 0, 0, time.Local), 1); got.Month() != time.February {
		t.Fatalf("a month on from 31 January is %v", got)
	}
}
