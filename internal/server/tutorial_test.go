package server

import (
	"testing"

	"barcarolle-rev/internal/msgpack"
)

// TestPrologueTutorial: a new guest starts at TutorialStep.Initial (the patched client then plays
// the prologue, adventures 91-94, skipping the two training battles) and the steps it reports are
// stored; 600 (after the last scene) is stored as 10000 and sets tutorialCompletedTime, a later
// 10000 keeps it.
func TestPrologueTutorial(t *testing.T) {
	ts, _ := newTestServerWith(t, nil)
	defer ts.Close()
	c := login(t, ts)
	rec := func() map[string]any {
		return map[string]any{"tutorialStep": c.fetchData("OwnerRecordInfoFetch", "tutorialStep"),
			"tutorialCompletedTime": c.fetchData("OwnerRecordInfoFetch", "tutorialCompletedTime")}
	}
	if r := rec(); toFloat(r["tutorialStep"]) != tutorialInitial || toFloat(r["tutorialCompletedTime"]) != 0 {
		t.Fatalf("new guest: %v", r)
	}
	for _, step := range []int{100, 200, 300, 400, 500} {
		if _, code := c.call("POST", "TutorialProgressUpdate", msgpack.Map{{Key: "tutorialStep", Value: step}}); code != "0" {
			t.Fatalf("TutorialProgressUpdate %d: %s", step, code)
		}
		if r := rec(); toFloat(r["tutorialStep"]) != float64(step) || toFloat(r["tutorialCompletedTime"]) != 0 {
			t.Fatalf("after %d: %v", step, r)
		}
	}
	// 600 (after adventure 94) ends the tutorial: the mission guide that follows can't load.
	c.call("POST", "TutorialProgressUpdate", msgpack.Map{{Key: "tutorialStep", Value: tutorialAdv4}})
	done := toFloat(rec()["tutorialCompletedTime"])
	if r := rec(); toFloat(r["tutorialStep"]) != tutorialCompleted || done == 0 {
		t.Fatalf("after 10000: %v", r)
	}
	c.call("POST", "TutorialProgressUpdate", msgpack.Map{{Key: "tutorialStep", Value: tutorialCompleted}})
	if again := toFloat(rec()["tutorialCompletedTime"]); again != done {
		t.Fatalf("tutorialCompletedTime moved: %v -> %v", done, again)
	}
}
