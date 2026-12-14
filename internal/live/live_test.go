package live

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestBindingsFollowBump(t *testing.T) {
	n, on, draft := 0, false, "a"
	var field *ui.Signal[string]
	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			ui.Text(F(func() string { return map[bool]string{true: "on", false: "off"}[on] }))
			Show(func() bool { return on }, func() { ui.Text("shown") })
			ui.Button("inc").OnClick(func() { n++; on = true; Bump() })
			field = Sig(&draft)
		})
	}, 200, 200)
	tt.Frame()
	if _, ok := tt.Find("off"); !ok {
		t.Fatal("binding did not show the state")
	}
	if err := tt.Click("inc"); err != nil {
		t.Fatal(err)
	}
	if _, ok := tt.Find("on"); !ok || n != 1 {
		t.Fatal("binding did not follow Bump")
	}
	if _, ok := tt.Find("shown"); !ok {
		t.Fatal("Show did not follow Bump")
	}
	// The field follows both ways.
	draft = "b"
	Bump()
	tt.Frame()
	if field.Peek() != "b" {
		t.Errorf("signal = %q after the state changed, want b", field.Peek())
	}
	field.Set("c")
	Sync() // as a handler does, before the watch runs
	if draft != "c" {
		t.Errorf("state = %q after Sync, want c", draft)
	}
	tt.Frame()
	if draft != "c" {
		t.Errorf("state = %q after the signal changed, want c", draft)
	}
}

func TestPageRemakesButNotWhenTyping(t *testing.T) {
	made, draft, on := 0, "", false
	var field *ui.Signal[string]
	tt := ui.NewTester(func() {
		Page(func() {
			made++
			field = Sig(&draft)
			ui.TextInput(field)
			ui.Button("toggle").OnClick(func() { on = !on; Bump() })
		})
	}, 200, 200)
	tt.Frame()
	if made != 1 {
		t.Fatalf("made %d times, want 1", made)
	}
	field.Set("x")
	tt.Frame()
	if made != 1 || draft != "x" {
		t.Errorf("typing remade the page (%d) or lost the text (%q)", made, draft)
	}
	if err := tt.Click("toggle"); err != nil {
		t.Fatal(err)
	}
	if made != 2 || !on {
		t.Errorf("a click made the page %d times, want 2", made)
	}
}

// PageOn reads its key as a Page would be made, never as text is typed
// beside it, and is made anew only as the key changes.
func TestPageOnReadsItsKeyOnlyAsAPageIsMade(t *testing.T) {
	reads, made, draft, key := 0, 0, "", 0
	var field *ui.Signal[string]
	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			field = Sig(&draft)
			ui.TextInput(field)
			PageOn(func() int { reads++; return key }, func(int) { made++ })
			ui.Button("same").OnClick(func() { Bump() })
			ui.Button("next").OnClick(func() { key++; Bump() })
		})
	}, 200, 200)
	tt.Frame()
	r := reads
	field.Set("x")
	tt.Frame()
	if draft != "x" {
		t.Fatalf("the text was lost: %q", draft)
	}
	if err := tt.Click("same"); err != nil {
		t.Fatal(err)
	}
	if reads != r+1 || made != 1 {
		t.Errorf("typing, then a Bump, read the key %d times and made it %d times, want 1 (the Bump's) and 1", reads-r, made)
	}
	if err := tt.Click("next"); err != nil {
		t.Fatal(err)
	}
	if made != 2 {
		t.Errorf("a new key made it %d times, want 2", made)
	}
}

// A posted function that Typed is not Bumped after: its text reaches the
// bindings, and the Page stays.
func TestPostThatTypedKeepsThePage(t *testing.T) {
	made, text := 0, ""
	var queue []func()
	post := Post(func(f func()) { queue = append(queue, f) })
	tt := ui.NewTester(func() {
		Page(func() { made++ })
		ui.Text(F(func() string { return text }))
	}, 200, 200)
	t.Cleanup(tt.Close)
	tt.Frame()
	run := func() {
		for _, f := range queue {
			f()
		}
		queue = nil
		tt.Frame()
	}
	post(func() { text = "a"; Typed() })
	run()
	if made != 1 || !tt.HasText("a") {
		t.Fatalf("a typed post made the page %d times, texts %q", made, tt.Texts())
	}
	post(func() { text = "b" })
	run()
	if made != 2 || !tt.HasText("b") {
		t.Fatalf("a post made the page %d times, want 2; texts %q", made, tt.Texts())
	}
}

// A handler that Syncs before the signal's own watch runs still Bumps: the
// bindings of the field follow.
func TestSyncInHandlerStillBumps(t *testing.T) {
	open := true
	var sg *ui.Signal[bool]
	tt := ui.NewTester(func() {
		sg = Sig(&open)
		ui.Text(F(func() string { return map[bool]string{true: "open", false: "closed"}[open] }))
		ui.Button("close").OnClick(func() {
			sg.Set(false)
			Sync() // as a handler reading the field does
		})
	}, 200, 200)
	tt.Frame()
	if err := tt.Click("close"); err != nil {
		t.Fatal(err)
	}
	if _, ok := tt.Find("closed"); !ok || open {
		t.Fatalf("open %v; the binding did not follow", open)
	}
}

// Functions posted into the window, as the app's are, Bump once in the
// next frame for all that ran before it: a burst of results makes a Page
// anew once.
func TestPostsInTheWindowBumpOncePerFrame(t *testing.T) {
	made, text := 0, ""
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		Page(func() { made++ })
		ui.Text(F(func() string { return text }))
	}, 200, 200)
	t.Cleanup(tt.Close)
	tt.Frame()
	post := Post(func(f func()) { c.Post(f) })
	for i := range 5 {
		post(func() { text = fmt.Sprint("r", i) })
	}
	tt.Frame()
	if made != 2 || !tt.HasText("r4") {
		t.Fatalf("five posts made the page %d times, want 2; texts %q", made, tt.Texts())
	}
	// A typed post after one that changed the shape still remakes it.
	post(func() { text = "shape" })
	post(func() { text = "typed"; Typed() })
	tt.Frame()
	if made != 3 || !tt.HasText("typed") {
		t.Fatalf("made %d times, want 3; texts %q", made, tt.Texts())
	}
	// Unchanged: no Bump at all.
	before := Rev()
	post(func() { Unchanged() })
	tt.Frame()
	if made != 3 || Rev() != before {
		t.Fatalf("an unchanged post made the page (%d) or bumped (%d → %d)", made, before, Rev())
	}
	// No frames come while the window is hidden: a post Bumps at once.
	tt.SetWindowHidden(true)
	tt.Frame()
	post(func() { text = "hidden" })
	tt.Frame()
	if made != 4 {
		t.Fatalf("a post in a hidden window made the page %d times, want 4", made)
	}
}

// A Topic's Bump runs its readers and makes no Page anew.
func TestTopicWakesOnlyItsReaders(t *testing.T) {
	made, status := 0, "idle"
	topic := NewTopic()
	tt := ui.NewTester(func() {
		Page(func() { made++ })
		ui.Text(F(func() string { topic.Get(); return status }))
	}, 200, 200)
	t.Cleanup(tt.Close)
	tt.Frame()
	status = "syncing"
	topic.Bump() // outside the window, as a test's own code: it runs in it
	tt.Frame()
	if made != 1 || !tt.HasText("syncing") {
		t.Fatalf("made %d, texts %q", made, tt.Texts())
	}
}

// A window hidden after a post asked for its frame, before that frame came,
// draws no frames (the host holds them; a Tester draws them anyway): the
// posts that run while it is hidden still Bump.
func TestPostBumpsInAWindowHiddenBeforeItsFrame(t *testing.T) {
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		Page(func() {})
	}, 200, 200)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.SetWindowHidden(true)
	tt.Frame()
	soon = true // asked for the frame the host now holds
	t.Cleanup(func() { soon = false })
	before := Rev()
	ran := false
	c.Post(func() {
		Post(func(f func()) { f() })(func() {})
		ran = Rev() != before
	})
	tt.Frame()
	if !ran {
		t.Fatal("a post in the window hidden before its frame did not Bump")
	}
}
